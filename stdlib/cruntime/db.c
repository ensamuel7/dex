/* Identity outside green builds, where green.c defines them first. */
#ifndef DEX_G_BLOCKING
#define DEX_G_BLOCKING(call) (call)
#endif
#ifndef DEX_G_MAYBLOCK
#define DEX_G_MAYBLOCK(call) (call)
#endif

#include <stdio.h>
#include <stdlib.h>
#include <string.h>
#include <strings.h>
#include <ctype.h>
#include <pthread.h>
#include <sqlite3.h>
#ifdef DEX_HAS_POSTGRES
#include <libpq-fe.h>
#include <poll.h>
#include <errno.h>
#endif
#ifdef DEX_HAS_MYSQL
// db.go finds the header on disk: nested under mysql/ for Homebrew, flat in the
// include directory for DBngin's and Oracle's builds.
#ifdef DEX_MYSQL_FLAT_HEADER
#include <mysql.h>
#else
#include <mysql/mysql.h>
#endif
#include <stdbool.h>
#endif
#ifdef DEX_HAS_MONGO
#include <mongoc/mongoc.h>
#endif

// Handles db.open can give out. A pooling library such as Savy opens one
// single-threaded handle per pooled connection, so this bounds the pool too.
// The slots are allocated as they are first used: a program that opens one
// connection pays for one.
#define DEX_DB_MAX_CONNS 128
// One per statement a pass of the event loop can send before its results are
// read, so as many as http.hold has tickets.
#define DEX_DB_MAX_RESULTS 65536
#define DEX_DB_PIPE_MAX 1024
#define DEX_DB_MAX_STMTS 64
// Server connections one shared Postgres handle keeps: DB_POOL_SIZE, 16 by
// default, at most DEX_DB_POOL_SIZE.
#define DEX_DB_POOL_SIZE 64
#define DEX_DB_POOL_DEFAULT 16

// A query result and a prepared statement are both row sources, and db.col and
// db.fill read a row from either, so the two share one handle space with a
// disjoint range each: a handle at or above DEX_DB_STMT_BASE names
// dex_db_stmts[handle - DEX_DB_STMT_BASE], and anything below it names
// dex_db_results[handle]. The alternative was a second set of column readers,
// which would have meant every projection in a program had to know which of the
// two produced its row — and a struct filled by db.fill would have needed two
// spellings of the same read.
#define DEX_DB_STMT_BASE (1 << 20)

#define DEX_DB_DRIVER_NONE 0
#define DEX_DB_DRIVER_SQLITE 1
#define DEX_DB_DRIVER_POSTGRES 2
#define DEX_DB_DRIVER_MYSQL 3
#define DEX_DB_DRIVER_MONGO 4

#ifdef DEX_HAS_MYSQL
// MySQL 8 made MYSQL_BIND's flags bool; MariaDB and older MySQL keep my_bool.
#if defined(MARIADB_BASE_VERSION) || !defined(MYSQL_VERSION_ID) || MYSQL_VERSION_ID < 80000
typedef my_bool dex_my_bool;
#else
typedef bool dex_my_bool;
#endif

typedef struct DexDbMyParam {
    int type;                        // 0 unbound or null, 1 integer, 2 double, 3 text
    long long i;
    double d;
    char* s;
    unsigned long len;
} DexDbMyParam;
#endif

#ifdef DEX_HAS_POSTGRES
typedef struct {
    PGconn* connections[DEX_DB_POOL_SIZE];
    int in_use[DEX_DB_POOL_SIZE];    // 0 = free, 1 = acquired
    // Bumped whenever an entry's socket is replaced, so anything cached against
    // a connection — a server-side prepared statement — knows it is stale.
    unsigned int generation[DEX_DB_POOL_SIZE];
    // queryParams/execParams statements this entry has prepared, made on first
    // use and touched only by whoever holds the entry (dex_db_pg_exec_cached).
    struct DexDbStmtCache* cache[DEX_DB_POOL_SIZE];
    int size;                         // actual number of connections
    // Kept so a dead entry can be rebuilt from scratch when PQreset cannot
    // revive it.
    char dsn[1024];
    pthread_mutex_t lock;
    pthread_cond_t available;
    int pipe_active;
    int pipe_entry;
    int pipe_count;
    int pipe_items[DEX_DB_PIPE_MAX];
} DexDbPool;
#endif

#ifdef DEX_HAS_MONGO
static int dex_mongo_initialized = 0;
#endif

typedef struct {
    int driver;
    sqlite3* sqlite_conn;
#ifdef DEX_HAS_POSTGRES
    DexDbPool pg_pool;
#endif
#ifdef DEX_HAS_MYSQL
    MYSQL* mysql_conn;
#endif
#ifdef DEX_HAS_MONGO
    mongoc_client_t* mongo_client;
    char mongo_dbname[256];
#endif
} DexDbConn;

typedef struct {
    int driver;
    // SQLite
    sqlite3_stmt* sqlite_stmt;
    int sqlite_done;
#ifdef DEX_HAS_POSTGRES
    // Postgres
    PGresult* pg_result;
    int pg_row;
    int pg_nrows;
    int pool_entry;   // index into the pool's connections array
    int pool_conn;    // which DexDbConn slot this came from
    int piped;
#endif
#ifdef DEX_HAS_MYSQL
    // MySQL
    MYSQL_RES* mysql_result;
    MYSQL_ROW mysql_row;
#endif
#ifdef DEX_HAS_MONGO
    // MongoDB
    mongoc_cursor_t* mongo_cursor;
    const bson_t* mongo_doc;
#endif
} DexDbResult;

typedef struct {
    int driver;
    int conn_slot; // which connection this stmt belongs to
    sqlite3_stmt* sqlite_stmt;
    // Stepping a SQLite statement again after it has returned SQLITE_DONE is
    // documented misuse, and a `while (db.next(stmt))` loop does exactly that
    // on its last iteration. The flag makes the step after the last row answer
    // false instead, the same way a result's does; db.reset clears it.
    int sqlite_done;
#ifdef DEX_HAS_POSTGRES
    // Which pool connections carry this statement, and at which generation. 0
    // means "not prepared there"; a generation mismatch means the socket was
    // replaced underneath it and it has to be prepared again.
    unsigned int prepared_gen[DEX_DB_POOL_SIZE];
    char* pg_sql;
    // Run through the entry's statement cache (dex_db_pg_exec_cached) rather
    // than prepared under its own name; pg_stmt_name is then given only if a
    // step has to fall back, inside a transaction or for db.send.
    int pg_cached;
    char pg_stmt_name[48];
    int pg_param_count;
    int pg_param_cap;
    char** pg_param_values;
    int* pg_param_lengths;
    PGresult* pg_result;
    int pg_current_row;
    int pg_num_rows;
#endif
#ifdef DEX_HAS_MYSQL
    MYSQL_STMT* mysql_stmt;
    // Bound values, kept until the statement runs on its first step.
    struct DexDbMyParam* my_params;
    int my_param_cap;
    // Every result column is fetched as text into its own buffer, and
    // my_row points at them, so a statement's row reads like a query's.
    MYSQL_BIND* my_binds;
    char** my_bufs;
    unsigned long* my_sizes;
    unsigned long* my_lengths;
    dex_my_bool* my_nulls;
    char** my_row;
    int my_cols;
    int my_executed;
    int my_done;
    long my_affected;
#endif
} DexDbStmt;

static DexDbConn* dex_db_conns[DEX_DB_MAX_CONNS];
// What an index no open has used reads as: no driver, so every call on it
// fails as a closed handle does.
static DexDbConn dex_db_conn_none;

static DexDbConn* dex_db_conn_at(int i) {
    DexDbConn* c = dex_db_conns[i];
    return c ? c : &dex_db_conn_none;
}
static DexDbResult dex_db_results[DEX_DB_MAX_RESULTS];
static DexDbStmt dex_db_stmts[DEX_DB_MAX_STMTS];
static pthread_mutex_t dex_db_mutex = PTHREAD_MUTEX_INITIALIZER;
static int dex_db_result_hint = 0;

/* Reserves a free result slot, or returns -1 when every one is taken. The scan
 * starts just past the last slot handed out: a pass that sends thousands of
 * statements and frees them in order finds each free slot at once instead of
 * walking past all the ones still held. */
static int dex_db_result_reserve(void) {
    DEX_G_MAYBLOCK(pthread_mutex_lock(&dex_db_mutex));
    int slot = -1;
    for (int n = 0; n < DEX_DB_MAX_RESULTS; n++) {
        int i = (dex_db_result_hint + n) % DEX_DB_MAX_RESULTS;
        if (dex_db_results[i].driver == DEX_DB_DRIVER_NONE) {
            dex_db_results[i].driver = -1; // reserve slot
            dex_db_result_hint = i + 1;
            slot = i;
            break;
        }
    }
    pthread_mutex_unlock(&dex_db_mutex);
    return slot;
}

// ==========================================================================
// A row, whichever table it came from
//
// Everything a column read needs, resolved from a handle once so that the six
// readers below are the same code for a result and for a prepared statement.
// driver is DEX_DB_DRIVER_NONE when the handle names nothing live, which is
// every reader's "return the zero value" case.
// ==========================================================================
typedef struct {
    int driver;
    sqlite3_stmt* sqlite_stmt;
#ifdef DEX_HAS_POSTGRES
    PGresult* pg_result;
    int       pg_row;
#endif
#ifdef DEX_HAS_MYSQL
    MYSQL_ROW mysql_row;
#endif
#ifdef DEX_HAS_MONGO
    const bson_t* mongo_doc;
#endif
} DexDbRow;

// Defined with the rest of the statement API, below; next() and free() route
// a statement handle to them.
_Bool dex_db_step(int stmt_id);
void dex_db_finalize(int stmt_id);
#ifdef DEX_HAS_POSTGRES
static void dex_db_pipe_collect(DexDbPool* pool);
static void dex_db_result_settle(DexDbResult* r);
#endif

// A statement handle back to its slot, or -1 if the handle is not one.
static int dex_db_stmt_slot(int handle) {
    int slot = handle - DEX_DB_STMT_BASE;
    if (slot < 0 || slot >= DEX_DB_MAX_STMTS) return -1;
    return slot;
}

static DexDbRow dex_db_row(int handle) {
    DexDbRow row;
    memset(&row, 0, sizeof(row));

    if (handle >= DEX_DB_STMT_BASE) {
        int slot = dex_db_stmt_slot(handle);
        if (slot < 0) return row;
        DexDbStmt* s = &dex_db_stmts[slot];
        // -1 is a slot reserved by a prepare still in flight, 0 is a free one.
        if (s->driver <= 0) return row;
        row.driver = s->driver;
        row.sqlite_stmt = s->sqlite_stmt;
#ifdef DEX_HAS_POSTGRES
        row.pg_result = s->pg_result;
        // dex_db_step advances the cursor past the row it is about to hand
        // over, so the current row is the one behind it — the opposite of a
        // result's pg_row, which a reader indexes directly.
        row.pg_row = s->pg_current_row - 1;
#endif
#ifdef DEX_HAS_MYSQL
        row.mysql_row = s->my_row;
#endif
        return row;
    }

    if (handle < 0 || handle >= DEX_DB_MAX_RESULTS) return row;
    DexDbResult* r = &dex_db_results[handle];
    if (r->driver <= 0) return row;
#ifdef DEX_HAS_POSTGRES
    dex_db_result_settle(r);
#endif
    row.driver = r->driver;
    row.sqlite_stmt = r->sqlite_stmt;
#ifdef DEX_HAS_POSTGRES
    row.pg_result = r->pg_result;
    row.pg_row = r->pg_row;
#endif
#ifdef DEX_HAS_MYSQL
    row.mysql_row = r->mysql_row;
#endif
#ifdef DEX_HAS_MONGO
    row.mongo_doc = r->mongo_doc;
#endif
    return row;
}

#ifdef DEX_HAS_POSTGRES
// Names are never reused, even after a statement slot is recycled: a stale
// prepared statement left on a connection must not collide with a new one.
static unsigned int dex_db_stmt_seq = 0;

#ifdef DEX_HAS_POSTGRES
// Gives a statement its own server-side name, once.
static void dex_db_pg_name_stmt(DexDbStmt* s) {
    if (s->pg_stmt_name[0]) return;
    DEX_G_MAYBLOCK(pthread_mutex_lock(&dex_db_mutex));
    unsigned int seq = ++dex_db_stmt_seq;
    pthread_mutex_unlock(&dex_db_mutex);
    snprintf(s->pg_stmt_name, sizeof(s->pg_stmt_name), "dex_ps_%u", seq);
}
#endif

// Bring one pool entry back to a usable state. The caller holds the entry
// (in_use is set) but must NOT hold the pool lock: reconnecting blocks, and
// every other thread would block behind it.
// How many connections a pool opens. Sixteen per process is generous on one
// host and ruinous across a dozen: Postgres spends max_connections across every
// client at once, so a fleet needs this turned down or a pooler in front.
static int dex_db_pool_size(void) {
    const char* env = getenv("DB_POOL_SIZE");
    if (!env || !*env) return DEX_DB_POOL_DEFAULT;
    int n = dex_parse_int(env);
    if (n < 1) n = 1;
    if (n > DEX_DB_POOL_SIZE) n = DEX_DB_POOL_SIZE;
    return n;
}

static int dex_db_pg_revive(DexDbPool* pool, int entry) {
    PGconn* pg = pool->connections[entry];
    if (pg && PQstatus(pg) == CONNECTION_OK) {
        return 1;
    }

    // PQreset reuses the parameters the connection was opened with and keeps
    // the same PGconn, so it is the cheap path back.
    if (pg) {
        PQreset(pg);
        if (PQstatus(pg) == CONNECTION_OK) {
            pool->generation[entry]++;
            return 1;
        }
        PQfinish(pg);
        pool->connections[entry] = NULL;
    }

    pg = DEX_G_BLOCKING(PQconnectdb(pool->dsn));
    if (PQstatus(pg) != CONNECTION_OK) {
        fprintf(stderr, "db: reconnect failed: %s", PQerrorMessage(pg));
        PQfinish(pg);
        pool->connections[entry] = NULL;
        return 0;
    }
    pool->connections[entry] = pg;
    pool->generation[entry]++;
    return 1;
}

// Returns a pool index whose connection has just been checked, or -1 when the
// database cannot be reached at all. Blocks while every entry is busy.
static int dex_db_pool_acquire(DexDbPool* pool) {
    dex_db_pipe_collect(pool);
    DEX_G_MAYBLOCK(pthread_mutex_lock(&pool->lock));
    int entry = -1;
    while (entry < 0) {
        for (int i = 0; i < pool->size; i++) {
            if (!pool->in_use[i]) {
                pool->in_use[i] = 1;
                entry = i;
                break;
            }
        }
        if (entry < 0) {
            DEX_G_MAYBLOCK(pthread_cond_wait(&pool->available, &pool->lock));
        }
    }
    pthread_mutex_unlock(&pool->lock);

    if (!dex_db_pg_revive(pool, entry)) {
        DEX_G_MAYBLOCK(pthread_mutex_lock(&pool->lock));
        pool->in_use[entry] = 0;
        pthread_cond_signal(&pool->available);
        pthread_mutex_unlock(&pool->lock);
        return -1;
    }
    return entry;
}

// Waits for one particular entry rather than whichever comes free. finalize()
// needs to visit every connection that carries a statement, which acquiring
// "any" entry cannot guarantee — it can hand back the same one every time.
static int dex_db_pool_acquire_entry(DexDbPool* pool, int entry) {
    if (entry < 0 || entry >= pool->size) return 0;
    dex_db_pipe_collect(pool);
    DEX_G_MAYBLOCK(pthread_mutex_lock(&pool->lock));
    while (pool->in_use[entry]) {
        DEX_G_MAYBLOCK(pthread_cond_wait(&pool->available, &pool->lock));
    }
    pool->in_use[entry] = 1;
    pthread_mutex_unlock(&pool->lock);
    return 1;
}

static void dex_db_pool_release(DexDbPool* pool, int entry) {
    if (entry < 0) return;
    DEX_G_MAYBLOCK(pthread_mutex_lock(&pool->lock));
    pool->in_use[entry] = 0;
    pthread_cond_signal(&pool->available);
    pthread_mutex_unlock(&pool->lock);
}

// Distinguishes a statement Postgres rejected — which leaves the connection
// perfectly usable — from a connection that died under it. Only the second is
// worth retrying.
static int dex_db_pg_broken(PGconn* pg) {
    return pg == NULL || PQstatus(pg) != CONNECTION_OK;
}
#endif

#ifdef DEX_GREEN
static __thread char dex_db_sqlstate__g[6];
__attribute__((noinline)) static __typeof__(dex_db_sqlstate__g)* dex_db_sqlstate__at(void) { __typeof__(dex_db_sqlstate__g)* p = &dex_db_sqlstate__g; __asm__ volatile("" : "+r"(p)); return p; }
#define dex_db_sqlstate (*dex_db_sqlstate__at())
#else
static __thread char dex_db_sqlstate[6];
#endif
#ifdef DEX_GREEN
static __thread char dex_db_errmsg__g[512];
__attribute__((noinline)) static __typeof__(dex_db_errmsg__g)* dex_db_errmsg__at(void) { __typeof__(dex_db_errmsg__g)* p = &dex_db_errmsg__g; __asm__ volatile("" : "+r"(p)); return p; }
#define dex_db_errmsg (*dex_db_errmsg__at())
#else
static __thread char dex_db_errmsg[512];
#endif

static void dex_db_note(const char* state, const char* message, const char* detail) {
    if (!state) { dex_db_sqlstate[0] = '\0'; dex_db_errmsg[0] = '\0'; return; }
    memcpy(dex_db_sqlstate, state, 5);
    dex_db_sqlstate[5] = '\0';
    snprintf(dex_db_errmsg, sizeof(dex_db_errmsg), "%s%s%s", message ? message : "",
        detail && *detail ? "\n" : "", detail && *detail ? detail : "");
    size_t n = strlen(dex_db_errmsg);
    while (n > 0 && (dex_db_errmsg[n - 1] == '\n' || dex_db_errmsg[n - 1] == ' ')) dex_db_errmsg[--n] = '\0';
}

// A broken constraint is the caller's to report, usually as a 422, so it is not logged as a database error.
static int dex_db_constraint_failed(void) {
    return dex_db_sqlstate[0] == '2' && dex_db_sqlstate[1] == '3';
}

#ifdef DEX_HAS_POSTGRES
static void dex_db_pg_note(PGresult* res, int ok) {
    if (ok) { dex_db_note(NULL, NULL, NULL); return; }
    const char* st = res ? PQresultErrorField(res, PG_DIAG_SQLSTATE) : NULL;
    if (!st || strlen(st) != 5) st = "08006";
    const char* primary = res ? PQresultErrorField(res, PG_DIAG_MESSAGE_PRIMARY) : NULL;
    const char* detail = res ? PQresultErrorField(res, PG_DIAG_MESSAGE_DETAIL) : NULL;
    dex_db_note(st, primary ? primary : "connection lost", detail);
}
#endif

// SQLite has no SQLSTATE, so its constraint failures are given the Postgres codes for the same thing; a caller checks
// for a unique violation the same way on either database.
static void dex_db_sqlite_note(sqlite3* db, int rc) {
    if (rc == SQLITE_OK || rc == SQLITE_ROW || rc == SQLITE_DONE) { dex_db_note(NULL, NULL, NULL); return; }
    int ext = db ? sqlite3_extended_errcode(db) : rc;
    const char* st = "HY000";
    switch (ext) {
        case SQLITE_CONSTRAINT_UNIQUE: case SQLITE_CONSTRAINT_PRIMARYKEY: st = "23505"; break;
        case SQLITE_CONSTRAINT_FOREIGNKEY: st = "23503"; break;
        case SQLITE_CONSTRAINT_NOTNULL: st = "23502"; break;
        case SQLITE_CONSTRAINT_CHECK: st = "23514"; break;
        default:
            if ((ext & 0xff) == SQLITE_BUSY || (ext & 0xff) == SQLITE_LOCKED) st = "55P03";
            else if ((ext & 0xff) == SQLITE_CONSTRAINT) st = "23000";
    }
    dex_db_note(st, db ? sqlite3_errmsg(db) : "error", NULL);
}

#ifdef DEX_HAS_MYSQL
// MySQL's own SQLSTATE puts every constraint under 23000, so the error number picks the specific code.
static void dex_db_mysql_note(unsigned int no, const char* state, const char* message) {
    if (no == 0) { dex_db_note(NULL, NULL, NULL); return; }
    const char* st = state && strlen(state) == 5 ? state : "HY000";
    if (no == 1062 || no == 1586) st = "23505";
    else if (no == 1451 || no == 1452 || no == 1216 || no == 1217) st = "23503";
    else if (no == 1048 || no == 1364) st = "23502";
    else if (no == 3819) st = "23514";
    else if (no == 2006 || no == 2013) st = "08006";
    dex_db_note(st, message, NULL);
}
#endif

#ifdef DEX_HAS_POSTGRES
// ==========================================================================
// Statement cache for queryParams / execParams
//
// PQexecParams makes Postgres parse and plan a statement on every call, which
// for the short lookups a web handler makes is most of what the server spends
// on them. Instead each pool connection prepares a statement the first time it
// sees its SQL text and re-runs it after that.
//
// Only plans are kept, never rows, so every call still reads current data.
// Postgres re-plans a prepared statement itself when a table it reads changes.
// The one change it refuses is a different set of result columns (SELECT *
// after ALTER TABLE), with 0A000; a statement the server no longer has (after
// DEALLOCATE or DISCARD) fails with 26000. Both fail before anything runs, so
// the statement is prepared again and retried once.
//
// Skipped inside a transaction, where a failed statement aborts the whole
// transaction and the retry could not run; for anything other than plain DML
// and queries; and entirely when DB_STATEMENT_CACHE=0, for a pooler such as
// PgBouncer in transaction mode, which cannot keep a statement on one
// connection. A reconnect bumps the entry's generation, which empties it.
// ==========================================================================
#define DEX_DB_STMT_CACHE 256

typedef struct {
    unsigned long long hash;
    char* sql;                       // NULL for an empty slot
    char name[24];
} DexDbCached;

typedef struct DexDbStmtCache {
    unsigned int generation;
    int used;                        // slots ever filled
    int evict;                       // next slot to give up once all are used
    DexDbCached items[DEX_DB_STMT_CACHE];
} DexDbStmtCache;

static unsigned int dex_db_cached_seq;

static int dex_db_stmt_cache_on(void) {
    static int on = -1;
    if (on < 0) {
        const char* env = getenv("DB_STATEMENT_CACHE");
        on = !(env && (strcmp(env, "0") == 0 || strcasecmp(env, "off") == 0 || strcasecmp(env, "false") == 0));
    }
    return on;
}

static int dex_db_cacheable(const char* sql) {
    static const char* const verbs[] = { "select", "insert", "update", "delete", "with", "values" };
    while (*sql == ' ' || *sql == '\t' || *sql == '\n' || *sql == '\r') sql++;
    for (size_t i = 0; i < sizeof(verbs) / sizeof(verbs[0]); i++) {
        size_t n = strlen(verbs[i]);
        if (strncasecmp(sql, verbs[i], n) == 0 && !isalnum((unsigned char)sql[n]) && sql[n] != '_') return 1;
    }
    return 0;
}

static unsigned long long dex_db_sql_hash(const char* sql) {
    unsigned long long h = 1469598103934665603ULL;
    for (const unsigned char* p = (const unsigned char*)sql; *p; p++) {
        h = (h ^ *p) * 1099511628211ULL;
    }
    return h;
}

static void dex_db_cache_clear(DexDbStmtCache* c) {
    for (int i = 0; i < c->used; i++) free(c->items[i].sql);
    c->used = 0;
    c->evict = 0;
}

static void dex_db_cache_drop(PGconn* pg, DexDbCached* it, int deallocate) {
    if (deallocate) {
        char sql[48];
        snprintf(sql, sizeof(sql), "DEALLOCATE %s", it->name);
        PQclear(DEX_G_BLOCKING(PQexec(pg, sql)));
    }
    free(it->sql);
    it->sql = NULL;
}

static void dex_db_cache_free(DexDbPool* pool) {
    for (int i = 0; i < DEX_DB_POOL_SIZE; i++) {
        if (!pool->cache[i]) continue;
        dex_db_cache_clear(pool->cache[i]);
        free(pool->cache[i]);
        pool->cache[i] = NULL;
    }
}

// Prepares sql into the held entry's cache unless it is there already. NULL on
// success; otherwise the failed result, for the caller to report and clear.
static PGresult* dex_db_pg_cache_prepare(DexDbPool* pool, int entry, const char* sql) {
    PGconn* pg = pool->connections[entry];
    DexDbStmtCache* c = pool->cache[entry];
    if (!c) {
        c = (DexDbStmtCache*)calloc(1, sizeof(DexDbStmtCache));
        if (!c) return NULL;
        c->generation = pool->generation[entry];
        pool->cache[entry] = c;
    }
    if (c->generation != pool->generation[entry]) {
        dex_db_cache_clear(c);
        c->generation = pool->generation[entry];
    }

    unsigned long long h = dex_db_sql_hash(sql);
    for (int i = 0; i < c->used; i++) {
        if (c->items[i].sql && c->items[i].hash == h && strcmp(c->items[i].sql, sql) == 0) return NULL;
    }

    DexDbCached* it = NULL;
    for (int i = 0; i < c->used; i++) {
        if (!c->items[i].sql) { it = &c->items[i]; break; }
    }
    if (!it && c->used < DEX_DB_STMT_CACHE) it = &c->items[c->used++];
    if (!it) {
        it = &c->items[c->evict];
        c->evict = (c->evict + 1) % DEX_DB_STMT_CACHE;
        dex_db_cache_drop(pg, it, 1);
    }

    snprintf(it->name, sizeof(it->name), "dex_qc_%u", __atomic_add_fetch(&dex_db_cached_seq, 1, __ATOMIC_RELAXED));
    PGresult* pr = DEX_G_BLOCKING(PQprepare(pg, it->name, sql, 0, NULL));
    if (PQresultStatus(pr) != PGRES_COMMAND_OK) return pr;
    PQclear(pr);
    it->hash = h;
    it->sql = dex_xstrdup(sql);
    return NULL;
}

// Runs sql on the held entry through its cached statement. NULL means the
// cache does not apply and the caller runs PQexecParams; otherwise the result,
// successful or not, for the caller to judge as it would PQexecParams's.
static PGresult* dex_db_pg_exec_cached(DexDbPool* pool, int entry, const char* sql, int nparams, const char** values) {
    PGconn* pg = pool->connections[entry];
    if (!dex_db_stmt_cache_on() || !dex_db_cacheable(sql) || PQtransactionStatus(pg) != PQTRANS_IDLE) return NULL;

    DexDbStmtCache* c = pool->cache[entry];
    if (!c) {
        c = (DexDbStmtCache*)calloc(1, sizeof(DexDbStmtCache));
        if (!c) return NULL;
        c->generation = pool->generation[entry];
        pool->cache[entry] = c;
    }
    if (c->generation != pool->generation[entry]) {
        dex_db_cache_clear(c);
        c->generation = pool->generation[entry];
    }

    unsigned long long h = dex_db_sql_hash(sql);
    DexDbCached* it = NULL;
    for (int i = 0; i < c->used; i++) {
        if (c->items[i].sql && c->items[i].hash == h && strcmp(c->items[i].sql, sql) == 0) {
            it = &c->items[i];
            break;
        }
    }

    for (int attempt = 0; attempt < 2; attempt++) {
        if (!it) {
            for (int i = 0; i < c->used && !it; i++) {
                if (!c->items[i].sql) it = &c->items[i];
            }
            if (!it && c->used < DEX_DB_STMT_CACHE) it = &c->items[c->used++];
            if (!it) {
                it = &c->items[c->evict];
                c->evict = (c->evict + 1) % DEX_DB_STMT_CACHE;
                dex_db_cache_drop(pg, it, 1);
            }

            snprintf(it->name, sizeof(it->name), "dex_qc_%u", __atomic_add_fetch(&dex_db_cached_seq, 1, __ATOMIC_RELAXED));
            PGresult* pr = DEX_G_BLOCKING(PQprepare(pg, it->name, sql, 0, NULL));
            if (PQresultStatus(pr) != PGRES_COMMAND_OK) return pr;
            PQclear(pr);
            it->hash = h;
            it->sql = dex_xstrdup(sql);
        }

        PGresult* res = DEX_G_BLOCKING(PQexecPrepared(pg, it->name, nparams, values, NULL, NULL, 0));
        ExecStatusType st = PQresultStatus(res);
        if (st == PGRES_TUPLES_OK || st == PGRES_COMMAND_OK || attempt == 1) return res;

        const char* code = PQresultErrorField(res, PG_DIAG_SQLSTATE);
        int changed = code && strcmp(code, "0A000") == 0;
        int gone = code && strcmp(code, "26000") == 0;
        if ((!changed && !gone) || PQtransactionStatus(pg) != PQTRANS_IDLE) return res;
        PQclear(res);
        dex_db_cache_drop(pg, it, changed);
        it = NULL;
    }
    return NULL;
}
#endif

char* dex_db_error_code(void) {
    return dex_xstrdup(dex_db_sqlstate);
}

char* dex_db_error_message(void) {
    return dex_xstrdup(dex_db_errmsg);
}

#ifdef DEX_HAS_MYSQL
// --- MySQL DSN parser ---
// Format: "host=localhost user=root password=secret dbname=mydb port=3306"
static void dex_db_parse_mysql_dsn(const char* dsn,
    char* host, char* user, char* password, char* dbname, unsigned int* port) {
    strcpy(host, "localhost");
    strcpy(user, "root");
    password[0] = '\0';
    dbname[0] = '\0';
    *port = 3306;

    const char* p = dsn;
    while (*p) {
        while (*p == ' ') p++;
        if (!*p) break;

        const char* key_start = p;
        while (*p && *p != '=') p++;
        if (!*p) break;
        size_t key_len = (size_t)(p - key_start);
        p++;

        const char* val_start = p;
        while (*p && *p != ' ') p++;
        size_t val_len = (size_t)(p - val_start);

        if (key_len == 4 && strncmp(key_start, "host", 4) == 0) {
            strncpy(host, val_start, val_len); host[val_len] = '\0';
        } else if (key_len == 4 && strncmp(key_start, "user", 4) == 0) {
            strncpy(user, val_start, val_len); user[val_len] = '\0';
        } else if (key_len == 8 && strncmp(key_start, "password", 8) == 0) {
            strncpy(password, val_start, val_len); password[val_len] = '\0';
        } else if (key_len == 6 && strncmp(key_start, "dbname", 6) == 0) {
            strncpy(dbname, val_start, val_len); dbname[val_len] = '\0';
        } else if (key_len == 4 && strncmp(key_start, "port", 4) == 0) {
            char port_str[16];
            if (val_len > 15) val_len = 15;
            strncpy(port_str, val_start, val_len); port_str[val_len] = '\0';
            *port = (unsigned int)dex_parse_int(port_str);
        }
    }
}
#endif

#ifdef DEX_HAS_MONGO
// --- MongoDB BSON field access by column index ---
static _Bool dex_db_mongo_iter_to(const bson_t* doc, int col, bson_iter_t* iter) {
    if (!doc) return 0;
    bson_iter_init(iter, doc);
    for (int i = 0; i <= col; i++) {
        if (!bson_iter_next(iter)) return 0;
    }
    return 1;
}
#endif

// ==========================================================================
// dex_db_open
// ==========================================================================
static int dex_db_open_with(const char* driver, const char* dsn, int single_threaded) {
    DEX_G_MAYBLOCK(pthread_mutex_lock(&dex_db_mutex));
    int slot = -1;
    for (int i = 0; i < DEX_DB_MAX_CONNS; i++) {
        if (!dex_db_conns[i]) dex_db_conns[i] = (DexDbConn*)dex_xcalloc(1, sizeof(DexDbConn));
        if (dex_db_conns[i]->driver == DEX_DB_DRIVER_NONE) {
            slot = i;
            dex_db_conns[i]->driver = -1; // reserve slot
            break;
        }
    }
    pthread_mutex_unlock(&dex_db_mutex);
    if (slot < 0) return -1;

    if (strcmp(driver, "sqlite") == 0) {
        sqlite3* db = NULL;
        int rc = single_threaded
            ? sqlite3_open_v2(dsn, &db, SQLITE_OPEN_READWRITE | SQLITE_OPEN_CREATE | SQLITE_OPEN_NOMUTEX, NULL)
            // FULLMUTEX, because a shared connection is used by the handler
            // pool and by spawned tasks at once, and the system library may
            // be built multi-threaded, where sqlite3_open gives a connection
            // no mutex of its own and two threads using it corrupt it.
            : sqlite3_open_v2(dsn, &db, SQLITE_OPEN_READWRITE | SQLITE_OPEN_CREATE | SQLITE_OPEN_FULLMUTEX, NULL);
        if (rc != SQLITE_OK) {
            if (db) sqlite3_close(db);
            DEX_G_MAYBLOCK(pthread_mutex_lock(&dex_db_mutex));
            memset(dex_db_conn_at(slot), 0, sizeof(DexDbConn));
            pthread_mutex_unlock(&dex_db_mutex);
            return -1;
        }
        DEX_G_MAYBLOCK(pthread_mutex_lock(&dex_db_mutex));
        dex_db_conn_at(slot)->driver = DEX_DB_DRIVER_SQLITE;
        dex_db_conn_at(slot)->sqlite_conn = db;
        pthread_mutex_unlock(&dex_db_mutex);
        return slot;

#ifdef DEX_HAS_POSTGRES
    } else if (strcmp(driver, "postgres") == 0) {
        DexDbPool* pool = &dex_db_conn_at(slot)->pg_pool;
        memset(pool, 0, sizeof(DexDbPool));
        pthread_mutex_init(&pool->lock, NULL);
        pthread_cond_init(&pool->available, NULL);
        strncpy(pool->dsn, dsn, sizeof(pool->dsn) - 1);
        pool->dsn[sizeof(pool->dsn) - 1] = '\0';
        // A connection only one thread uses at a time needs only one server connection.
        int want = single_threaded ? 1 : dex_db_pool_size();
        for (int i = 0; i < want; i++) {
            PGconn* pg = DEX_G_BLOCKING(PQconnectdb(dsn));
            if (PQstatus(pg) != CONNECTION_OK) {
                PQfinish(pg);
                // Close any connections already opened
                for (int j = 0; j < i; j++) {
                    PQfinish(pool->connections[j]);
                }
                pthread_mutex_destroy(&pool->lock);
                pthread_cond_destroy(&pool->available);
                DEX_G_MAYBLOCK(pthread_mutex_lock(&dex_db_mutex));
                memset(dex_db_conn_at(slot), 0, sizeof(DexDbConn));
                pthread_mutex_unlock(&dex_db_mutex);
                return -1;
            }
            pool->connections[i] = pg;
            pool->in_use[i] = 0;
            // Generations count from 1 so that 0 can mean "never prepared here".
            pool->generation[i] = 1;
        }
        pool->size = want;
        DEX_G_MAYBLOCK(pthread_mutex_lock(&dex_db_mutex));
        dex_db_conn_at(slot)->driver = DEX_DB_DRIVER_POSTGRES;
        pthread_mutex_unlock(&dex_db_mutex);
        return slot;
#endif

#ifdef DEX_HAS_MYSQL
    } else if (strcmp(driver, "mysql") == 0) {
        MYSQL* my = mysql_init(NULL);
        if (!my) {
            DEX_G_MAYBLOCK(pthread_mutex_lock(&dex_db_mutex));
            memset(dex_db_conn_at(slot), 0, sizeof(DexDbConn));
            pthread_mutex_unlock(&dex_db_mutex);
            return -1;
        }

        char host[256], user[256], password[256], dbname[256];
        unsigned int port = 3306;
        dex_db_parse_mysql_dsn(dsn, host, user, password, dbname, &port);

        const char* db_param = dbname[0] ? dbname : NULL;
        const char* pass_param = password[0] ? password : NULL;

        if (!DEX_G_BLOCKING(mysql_real_connect(my, host, user, pass_param, db_param, port, NULL, 0))) {
            mysql_close(my);
            DEX_G_MAYBLOCK(pthread_mutex_lock(&dex_db_mutex));
            memset(dex_db_conn_at(slot), 0, sizeof(DexDbConn));
            pthread_mutex_unlock(&dex_db_mutex);
            return -1;
        }
        DEX_G_MAYBLOCK(pthread_mutex_lock(&dex_db_mutex));
        dex_db_conn_at(slot)->driver = DEX_DB_DRIVER_MYSQL;
        dex_db_conn_at(slot)->mysql_conn = my;
        pthread_mutex_unlock(&dex_db_mutex);
        return slot;
#endif

#ifdef DEX_HAS_MONGO
    } else if (strcmp(driver, "mongo") == 0) {
        if (!dex_mongo_initialized) {
            mongoc_init();
            dex_mongo_initialized = 1;
        }
        mongoc_client_t* client = mongoc_client_new(dsn);
        if (!client) {
            DEX_G_MAYBLOCK(pthread_mutex_lock(&dex_db_mutex));
            memset(dex_db_conn_at(slot), 0, sizeof(DexDbConn));
            pthread_mutex_unlock(&dex_db_mutex);
            return -1;
        }

        // Extract database name from URI
        mongoc_uri_t* uri = mongoc_uri_new(dsn);
        const char* dbname = uri ? mongoc_uri_get_database(uri) : NULL;

        DEX_G_MAYBLOCK(pthread_mutex_lock(&dex_db_mutex));
        dex_db_conn_at(slot)->driver = DEX_DB_DRIVER_MONGO;
        dex_db_conn_at(slot)->mongo_client = client;
        if (dbname && dbname[0]) {
            strncpy(dex_db_conn_at(slot)->mongo_dbname, dbname, 255);
            dex_db_conn_at(slot)->mongo_dbname[255] = '\0';
        } else {
            strcpy(dex_db_conn_at(slot)->mongo_dbname, "test");
        }
        pthread_mutex_unlock(&dex_db_mutex);
        if (uri) mongoc_uri_destroy(uri);
        return slot;
#endif
    }
    // Unknown driver — release the reserved slot
    DEX_G_MAYBLOCK(pthread_mutex_lock(&dex_db_mutex));
    memset(dex_db_conn_at(slot), 0, sizeof(DexDbConn));
    pthread_mutex_unlock(&dex_db_mutex);
    return -1;
}

int dex_db_open(const char* driver, const char* dsn) {
    return dex_db_open_with(driver, dsn, 0);
}

int dex_db_open_single_threaded(const char* driver, const char* dsn) {
    return dex_db_open_with(driver, dsn, 1);
}

// ==========================================================================
// dex_db_exec
// ==========================================================================
int dex_db_exec(int conn, const char* sql) {
    if (conn < 0 || conn >= DEX_DB_MAX_CONNS) return -1;
    DexDbConn* c = dex_db_conn_at(conn);

    if (c->driver == DEX_DB_DRIVER_SQLITE) {
        char* err = NULL;
        int rc = sqlite3_exec(c->sqlite_conn, sql, NULL, NULL, &err);
        if (err) sqlite3_free(err);
        dex_db_sqlite_note(c->sqlite_conn, rc);
        if (rc != SQLITE_OK) return -1;
        return sqlite3_changes(c->sqlite_conn);

#ifdef DEX_HAS_POSTGRES
    } else if (c->driver == DEX_DB_DRIVER_POSTGRES) {
        DexDbPool* pool = &c->pg_pool;
        int entry = dex_db_pool_acquire(pool);
        if (entry < 0) { dex_db_pg_note(NULL, 0); return -1; }

        // Two attempts: a connection checked out a moment ago can still die
        // before the statement lands on it, which is exactly what a database
        // restart looks like from here. A statement Postgres rejects on a
        // healthy connection is not retried — it would only fail again.
        int n = -1;
        for (int attempt = 0; attempt < 2; attempt++) {
            PGresult* res = DEX_G_BLOCKING(PQexec(pool->connections[entry], sql));
            ExecStatusType status = PQresultStatus(res);
            dex_db_pg_note(res, status == PGRES_COMMAND_OK || status == PGRES_TUPLES_OK);
            if (status == PGRES_COMMAND_OK || status == PGRES_TUPLES_OK) {
                char* affected = PQcmdTuples(res);
                n = (affected && affected[0] != '\0') ? dex_parse_int(affected) : 0;
                PQclear(res);
                break;
            }
            int broken = dex_db_pg_broken(pool->connections[entry]);
            if (!broken && !dex_db_constraint_failed()) {
                fprintf(stderr, "db.exec error: %s", PQerrorMessage(pool->connections[entry]));
            }
            PQclear(res);
            if (!broken || attempt == 1) break;
            if (!dex_db_pg_revive(pool, entry)) break;
        }
        dex_db_pool_release(pool, entry);
        return n;
#endif

#ifdef DEX_HAS_MYSQL
    } else if (c->driver == DEX_DB_DRIVER_MYSQL) {
        if (DEX_G_BLOCKING(mysql_query(c->mysql_conn, sql)) != 0) {
            dex_db_mysql_note(mysql_errno(c->mysql_conn), mysql_sqlstate(c->mysql_conn), mysql_error(c->mysql_conn));
            return -1;
        }
        dex_db_mysql_note(0, NULL, NULL);
        MYSQL_RES* res = mysql_store_result(c->mysql_conn);
        if (res) mysql_free_result(res);
        return (int)mysql_affected_rows(c->mysql_conn);
#endif

#ifdef DEX_HAS_MONGO
    } else if (c->driver == DEX_DB_DRIVER_MONGO) {
        bson_error_t error;
        bson_t* command = bson_new_from_json((const uint8_t*)sql, -1, &error);
        if (!command) return -1;

        bson_t reply;
        mongoc_database_t* db = mongoc_client_get_database(c->mongo_client, c->mongo_dbname);
        _Bool ok = mongoc_database_command_simple(db, command, NULL, &reply, &error);

        int n = 0;
        if (ok) {
            bson_iter_t iter;
            if (bson_iter_init_find(&iter, &reply, "n")) {
                n = bson_iter_int32(&iter);
            }
        }
        bson_destroy(command);
        bson_destroy(&reply);
        mongoc_database_destroy(db);
        return ok ? n : -1;
#endif
    }
    return -1;
}

// ==========================================================================
// dex_db_query
// ==========================================================================
int dex_db_query(int conn, const char* sql) {
    if (conn < 0 || conn >= DEX_DB_MAX_CONNS) return -1;
    DexDbConn* c = dex_db_conn_at(conn);

    int slot = dex_db_result_reserve();
    if (slot < 0) return -1;

    if (c->driver == DEX_DB_DRIVER_SQLITE) {
        sqlite3_stmt* stmt = NULL;
        int rc = sqlite3_prepare_v2(c->sqlite_conn, sql, -1, &stmt, NULL);
        if (rc != SQLITE_OK) {
            DEX_G_MAYBLOCK(pthread_mutex_lock(&dex_db_mutex));
            memset(&dex_db_results[slot], 0, sizeof(DexDbResult));
            pthread_mutex_unlock(&dex_db_mutex);
            return -1;
        }
        DEX_G_MAYBLOCK(pthread_mutex_lock(&dex_db_mutex));
        dex_db_results[slot].driver = DEX_DB_DRIVER_SQLITE;
        dex_db_results[slot].sqlite_stmt = stmt;
        dex_db_results[slot].sqlite_done = 0;
        pthread_mutex_unlock(&dex_db_mutex);
        return slot;

#ifdef DEX_HAS_POSTGRES
    } else if (c->driver == DEX_DB_DRIVER_POSTGRES) {
        DexDbPool* pool = &c->pg_pool;
        int entry = dex_db_pool_acquire(pool);
        if (entry < 0) {
            DEX_G_MAYBLOCK(pthread_mutex_lock(&dex_db_mutex));
            memset(&dex_db_results[slot], 0, sizeof(DexDbResult));
            pthread_mutex_unlock(&dex_db_mutex);
            return -1;
        }

        PGresult* res = NULL;
        for (int attempt = 0; attempt < 2; attempt++) {
            res = DEX_G_BLOCKING(PQexec(pool->connections[entry], sql));
            dex_db_pg_note(res, PQresultStatus(res) == PGRES_TUPLES_OK);
            if (PQresultStatus(res) == PGRES_TUPLES_OK) break;
            int broken = dex_db_pg_broken(pool->connections[entry]);
            if (!broken && !dex_db_constraint_failed()) {
                fprintf(stderr, "db.query error: %s", PQerrorMessage(pool->connections[entry]));
            }
            PQclear(res);
            res = NULL;
            if (!broken || attempt == 1) break;
            if (!dex_db_pg_revive(pool, entry)) break;
        }

        // A PGresult owns its rows outright, so the connection goes back now
        // rather than at db.free(). A caller who forgets to free leaks one
        // result slot instead of permanently costing the pool a connection.
        dex_db_pool_release(pool, entry);

        if (!res) {
            DEX_G_MAYBLOCK(pthread_mutex_lock(&dex_db_mutex));
            memset(&dex_db_results[slot], 0, sizeof(DexDbResult));
            pthread_mutex_unlock(&dex_db_mutex);
            return -1;
        }

        DEX_G_MAYBLOCK(pthread_mutex_lock(&dex_db_mutex));
        dex_db_results[slot].driver = DEX_DB_DRIVER_POSTGRES;
        dex_db_results[slot].pg_result = res;
        dex_db_results[slot].pg_row = -1;
        dex_db_results[slot].pg_nrows = PQntuples(res);
        dex_db_results[slot].pool_entry = -1;
        dex_db_results[slot].pool_conn = -1;
        pthread_mutex_unlock(&dex_db_mutex);
        return slot;
#endif

#ifdef DEX_HAS_MYSQL
    } else if (c->driver == DEX_DB_DRIVER_MYSQL) {
        if (DEX_G_BLOCKING(mysql_query(c->mysql_conn, sql)) != 0) {
            dex_db_mysql_note(mysql_errno(c->mysql_conn), mysql_sqlstate(c->mysql_conn), mysql_error(c->mysql_conn));
            DEX_G_MAYBLOCK(pthread_mutex_lock(&dex_db_mutex));
            memset(&dex_db_results[slot], 0, sizeof(DexDbResult));
            pthread_mutex_unlock(&dex_db_mutex);
            return -1;
        }
        MYSQL_RES* res = mysql_store_result(c->mysql_conn);
        if (!res) {
            DEX_G_MAYBLOCK(pthread_mutex_lock(&dex_db_mutex));
            memset(&dex_db_results[slot], 0, sizeof(DexDbResult));
            pthread_mutex_unlock(&dex_db_mutex);
            return -1;
        }
        DEX_G_MAYBLOCK(pthread_mutex_lock(&dex_db_mutex));
        dex_db_results[slot].driver = DEX_DB_DRIVER_MYSQL;
        dex_db_results[slot].mysql_result = res;
        pthread_mutex_unlock(&dex_db_mutex);
        return slot;
#endif

#ifdef DEX_HAS_MONGO
    } else if (c->driver == DEX_DB_DRIVER_MONGO) {
        // sql parameter is the collection name
        mongoc_collection_t* coll = mongoc_client_get_collection(
            c->mongo_client, c->mongo_dbname, sql);
        bson_t* filter = bson_new();
        mongoc_cursor_t* cursor = mongoc_collection_find_with_opts(coll, filter, NULL, NULL);
        bson_destroy(filter);
        mongoc_collection_destroy(coll);

        DEX_G_MAYBLOCK(pthread_mutex_lock(&dex_db_mutex));
        dex_db_results[slot].driver = DEX_DB_DRIVER_MONGO;
        dex_db_results[slot].mongo_cursor = cursor;
        pthread_mutex_unlock(&dex_db_mutex);
        return slot;
#endif
    }
    // Unknown driver — release the reserved slot
    DEX_G_MAYBLOCK(pthread_mutex_lock(&dex_db_mutex));
    memset(&dex_db_results[slot], 0, sizeof(DexDbResult));
    pthread_mutex_unlock(&dex_db_mutex);
    return -1;
}

// ==========================================================================
// dex_db_next
// ==========================================================================
_Bool dex_db_next(int rows) {
    // A prepared statement advances with step, not with a cursor into stored
    // rows, so next() on one is step(). Both spellings exist because both read
    // naturally — `while (db.next(rows))` over a query, `db.step(stmt)` for a
    // statement run once — and a caller should not have to pick by handle kind.
    if (rows >= DEX_DB_STMT_BASE) return dex_db_step(rows);
    if (rows < 0 || rows >= DEX_DB_MAX_RESULTS) return 0;
    DexDbResult* r = &dex_db_results[rows];

    if (r->driver == DEX_DB_DRIVER_SQLITE) {
        if (r->sqlite_done) return 0;
        int rc = DEX_G_MAYBLOCK(sqlite3_step(r->sqlite_stmt));
        dex_db_sqlite_note(sqlite3_db_handle(r->sqlite_stmt), rc);
        if (rc == SQLITE_ROW) return 1;
        r->sqlite_done = 1;
        return 0;

#ifdef DEX_HAS_POSTGRES
    } else if (r->driver == DEX_DB_DRIVER_POSTGRES) {
        dex_db_result_settle(r);
        r->pg_row++;
        return r->pg_row < r->pg_nrows;
#endif

#ifdef DEX_HAS_MYSQL
    } else if (r->driver == DEX_DB_DRIVER_MYSQL) {
        r->mysql_row = mysql_fetch_row(r->mysql_result);
        return r->mysql_row != NULL;
#endif

#ifdef DEX_HAS_MONGO
    } else if (r->driver == DEX_DB_DRIVER_MONGO) {
        return mongoc_cursor_next(r->mongo_cursor, &r->mongo_doc);
#endif
    }
    return 0;
}

// ==========================================================================
// dex_db_col_int
// ==========================================================================
int dex_db_col_int(int rows, int col) {
    DexDbRow _row = dex_db_row(rows);
    DexDbRow* r = &_row;

    if (r->driver == DEX_DB_DRIVER_SQLITE) {
        return sqlite3_column_int(r->sqlite_stmt, col);

#ifdef DEX_HAS_POSTGRES
    } else if (r->driver == DEX_DB_DRIVER_POSTGRES) {
        char* val = PQgetvalue(r->pg_result, r->pg_row, col);
        if (!val || val[0] == '\0') return 0;
        return dex_parse_int(val);
#endif

#ifdef DEX_HAS_MYSQL
    } else if (r->driver == DEX_DB_DRIVER_MYSQL) {
        if (!r->mysql_row || !r->mysql_row[col]) return 0;
        return dex_parse_int(r->mysql_row[col]);
#endif

#ifdef DEX_HAS_MONGO
    } else if (r->driver == DEX_DB_DRIVER_MONGO) {
        bson_iter_t iter;
        if (!dex_db_mongo_iter_to(r->mongo_doc, col, &iter)) return 0;
        if (BSON_ITER_HOLDS_INT32(&iter)) return bson_iter_int32(&iter);
        if (BSON_ITER_HOLDS_INT64(&iter)) return (int)bson_iter_int64(&iter);
        if (BSON_ITER_HOLDS_DOUBLE(&iter)) return (int)bson_iter_double(&iter);
        if (BSON_ITER_HOLDS_UTF8(&iter)) return dex_parse_int(bson_iter_utf8(&iter, NULL));
        return 0;
#endif
    }
    return 0;
}

// ==========================================================================
// dex_db_col_long
//
// The 64-bit read. dex_db_col_int truncates anything past 2^31, which matters
// for an id column on a table that has been running for a while, so a long
// field goes through here rather than through the int reader.
// ==========================================================================
long dex_db_col_long(int rows, int col) {
    DexDbRow _row = dex_db_row(rows);
    DexDbRow* r = &_row;

    if (r->driver == DEX_DB_DRIVER_SQLITE) {
        return (long)sqlite3_column_int64(r->sqlite_stmt, col);

#ifdef DEX_HAS_POSTGRES
    } else if (r->driver == DEX_DB_DRIVER_POSTGRES) {
        char* val = PQgetvalue(r->pg_result, r->pg_row, col);
        if (!val || val[0] == '\0') return 0;
        return dex_parse_long(val);
#endif

#ifdef DEX_HAS_MYSQL
    } else if (r->driver == DEX_DB_DRIVER_MYSQL) {
        if (!r->mysql_row || !r->mysql_row[col]) return 0;
        return dex_parse_long(r->mysql_row[col]);
#endif

#ifdef DEX_HAS_MONGO
    } else if (r->driver == DEX_DB_DRIVER_MONGO) {
        bson_iter_t iter;
        if (!dex_db_mongo_iter_to(r->mongo_doc, col, &iter)) return 0;
        if (BSON_ITER_HOLDS_INT64(&iter)) return (long)bson_iter_int64(&iter);
        if (BSON_ITER_HOLDS_INT32(&iter)) return (long)bson_iter_int32(&iter);
        if (BSON_ITER_HOLDS_DOUBLE(&iter)) return (long)bson_iter_double(&iter);
        if (BSON_ITER_HOLDS_UTF8(&iter)) return dex_parse_long(bson_iter_utf8(&iter, NULL));
        return 0;
#endif
    }
    return 0;
}

// ==========================================================================
// dex_db_col_str
// ==========================================================================
_Bool dex_db_is_null(int rows, int col) {
    DexDbRow _row = dex_db_row(rows);
    DexDbRow* r = &_row;
    if (col < 0) return 1;
    if (r->driver == DEX_DB_DRIVER_SQLITE) {
        if (!r->sqlite_stmt || col >= sqlite3_column_count(r->sqlite_stmt)) return 1;
        return sqlite3_column_type(r->sqlite_stmt, col) == SQLITE_NULL;
#ifdef DEX_HAS_POSTGRES
    } else if (r->driver == DEX_DB_DRIVER_POSTGRES) {
        if (!r->pg_result || r->pg_row < 0 || r->pg_row >= PQntuples(r->pg_result) || col >= PQnfields(r->pg_result)) return 1;
        return PQgetisnull(r->pg_result, r->pg_row, col) != 0;
#endif
#ifdef DEX_HAS_MYSQL
    } else if (r->driver == DEX_DB_DRIVER_MYSQL) {
        return !r->mysql_row || !r->mysql_row[col];
#endif
    }
    return 1;
}

const char* dex_db_col_str(int rows, int col) {
    DexDbRow _row = dex_db_row(rows);
    DexDbRow* r = &_row;

    if (r->driver == DEX_DB_DRIVER_SQLITE) {
        const unsigned char* text = sqlite3_column_text(r->sqlite_stmt, col);
        if (!text) {
            char* empty = (char*)dex_xmalloc(1);
            if (!empty) return dex_xstrdup("");
            empty[0] = '\0';
            return empty;
        }
        size_t len = strlen((const char*)text);
        char* copy = (char*)dex_xmalloc(len + 1);
        if (!copy) return dex_xstrdup("");
        memcpy(copy, text, len + 1);
        return copy;

#ifdef DEX_HAS_POSTGRES
    } else if (r->driver == DEX_DB_DRIVER_POSTGRES) {
        char* val = PQgetvalue(r->pg_result, r->pg_row, col);
        if (!val) {
            char* empty = (char*)dex_xmalloc(1);
            if (!empty) return dex_xstrdup("");
            empty[0] = '\0';
            return empty;
        }
        size_t len = (size_t)PQgetlength(r->pg_result, r->pg_row, col);
        char* copy = (char*)dex_xmalloc(len + 1);
        if (!copy) return dex_xstrdup("");
        memcpy(copy, val, len);
        copy[len] = '\0';
        return copy;
#endif

#ifdef DEX_HAS_MYSQL
    } else if (r->driver == DEX_DB_DRIVER_MYSQL) {
        if (!r->mysql_row || !r->mysql_row[col]) {
            char* empty = (char*)dex_xmalloc(1);
            if (!empty) return dex_xstrdup("");
            empty[0] = '\0';
            return empty;
        }
        size_t len = strlen(r->mysql_row[col]);
        char* copy = (char*)dex_xmalloc(len + 1);
        if (!copy) return dex_xstrdup("");
        memcpy(copy, r->mysql_row[col], len + 1);
        return copy;
#endif

#ifdef DEX_HAS_MONGO
    } else if (r->driver == DEX_DB_DRIVER_MONGO) {
        bson_iter_t iter;
        if (!dex_db_mongo_iter_to(r->mongo_doc, col, &iter)) {
            char* empty = (char*)dex_xmalloc(1);
            if (!empty) return dex_xstrdup("");
            empty[0] = '\0';
            return empty;
        }
        if (BSON_ITER_HOLDS_UTF8(&iter)) {
            const char* val = bson_iter_utf8(&iter, NULL);
            size_t len = strlen(val);
            char* copy = (char*)dex_xmalloc(len + 1);
            if (!copy) return dex_xstrdup("");
            memcpy(copy, val, len + 1);
            return copy;
        }
        // Convert non-string types to string
        char buf[64];
        if (BSON_ITER_HOLDS_INT32(&iter)) {
            snprintf(buf, sizeof(buf), "%d", bson_iter_int32(&iter));
        } else if (BSON_ITER_HOLDS_INT64(&iter)) {
            snprintf(buf, sizeof(buf), "%lld", (long long)bson_iter_int64(&iter));
        } else if (BSON_ITER_HOLDS_DOUBLE(&iter)) {
            dex_fmt_double(buf, sizeof(buf), bson_iter_double(&iter));
        } else if (BSON_ITER_HOLDS_BOOL(&iter)) {
            snprintf(buf, sizeof(buf), "%s", bson_iter_bool(&iter) ? "true" : "false");
        } else if (BSON_ITER_HOLDS_OID(&iter)) {
            bson_oid_to_string(bson_iter_oid(&iter), buf);
        } else {
            buf[0] = '\0';
        }
        size_t len = strlen(buf);
        char* copy = (char*)dex_xmalloc(len + 1);
        if (!copy) return dex_xstrdup("");
        memcpy(copy, buf, len + 1);
        return copy;
#endif
    }

    char* empty = (char*)dex_xmalloc(1);
    if (!empty) return dex_xstrdup("");
    empty[0] = '\0';
    return empty;
}

// ==========================================================================
// dex_db_col_dexstr — return DexString* directly (single alloc, single copy)
// ==========================================================================
DexString* dex_db_col_dexstr(int rows, int col) {
    DexDbRow _row = dex_db_row(rows);
    DexDbRow* r = &_row;

    if (r->driver == DEX_DB_DRIVER_SQLITE) {
        const unsigned char* text = sqlite3_column_text(r->sqlite_stmt, col);
        if (!text) return dex_string_new("", 0);
        int nbytes = sqlite3_column_bytes(r->sqlite_stmt, col);
        return dex_string_new((const char*)text, (size_t)nbytes);

#ifdef DEX_HAS_POSTGRES
    } else if (r->driver == DEX_DB_DRIVER_POSTGRES) {
        char* val = PQgetvalue(r->pg_result, r->pg_row, col);
        if (!val) return dex_string_new("", 0);
        int len = PQgetlength(r->pg_result, r->pg_row, col);
        return dex_string_new(val, (size_t)len);
#endif

#ifdef DEX_HAS_MYSQL
    } else if (r->driver == DEX_DB_DRIVER_MYSQL) {
        if (!r->mysql_row || !r->mysql_row[col]) return dex_string_new("", 0);
        size_t len = strlen(r->mysql_row[col]);
        return dex_string_new(r->mysql_row[col], len);
#endif

#ifdef DEX_HAS_MONGO
    } else if (r->driver == DEX_DB_DRIVER_MONGO) {
        bson_iter_t iter;
        if (!dex_db_mongo_iter_to(r->mongo_doc, col, &iter)) return dex_string_new("", 0);
        if (BSON_ITER_HOLDS_UTF8(&iter)) {
            uint32_t ulen = 0;
            const char* val = bson_iter_utf8(&iter, &ulen);
            return dex_string_new(val, (size_t)ulen);
        }
        // Convert non-string types to string
        char buf[64];
        if (BSON_ITER_HOLDS_INT32(&iter)) {
            snprintf(buf, sizeof(buf), "%d", bson_iter_int32(&iter));
        } else if (BSON_ITER_HOLDS_INT64(&iter)) {
            snprintf(buf, sizeof(buf), "%lld", (long long)bson_iter_int64(&iter));
        } else if (BSON_ITER_HOLDS_DOUBLE(&iter)) {
            dex_fmt_double(buf, sizeof(buf), bson_iter_double(&iter));
        } else if (BSON_ITER_HOLDS_BOOL(&iter)) {
            snprintf(buf, sizeof(buf), "%s", bson_iter_bool(&iter) ? "true" : "false");
        } else if (BSON_ITER_HOLDS_OID(&iter)) {
            bson_oid_to_string(bson_iter_oid(&iter), buf);
        } else {
            buf[0] = '\0';
        }
        return dex_string_new(buf, strlen(buf));
#endif
    }

    return dex_string_new("", 0);
}

// ==========================================================================
// dex_db_col_double
// ==========================================================================
double dex_db_col_double(int rows, int col) {
    DexDbRow _row = dex_db_row(rows);
    DexDbRow* r = &_row;

    if (r->driver == DEX_DB_DRIVER_SQLITE) {
        return sqlite3_column_double(r->sqlite_stmt, col);

#ifdef DEX_HAS_POSTGRES
    } else if (r->driver == DEX_DB_DRIVER_POSTGRES) {
        char* val = PQgetvalue(r->pg_result, r->pg_row, col);
        if (!val || val[0] == '\0') return 0.0;
        return dex_parse_double(val);
#endif

#ifdef DEX_HAS_MYSQL
    } else if (r->driver == DEX_DB_DRIVER_MYSQL) {
        if (!r->mysql_row || !r->mysql_row[col]) return 0.0;
        return dex_parse_double(r->mysql_row[col]);
#endif

#ifdef DEX_HAS_MONGO
    } else if (r->driver == DEX_DB_DRIVER_MONGO) {
        bson_iter_t iter;
        if (!dex_db_mongo_iter_to(r->mongo_doc, col, &iter)) return 0.0;
        if (BSON_ITER_HOLDS_DOUBLE(&iter)) return bson_iter_double(&iter);
        if (BSON_ITER_HOLDS_INT32(&iter)) return (double)bson_iter_int32(&iter);
        if (BSON_ITER_HOLDS_INT64(&iter)) return (double)bson_iter_int64(&iter);
        if (BSON_ITER_HOLDS_UTF8(&iter)) return dex_parse_double(bson_iter_utf8(&iter, NULL));
        return 0.0;
#endif
    }
    return 0.0;
}

// ==========================================================================
// dex_db_col_bool
// ==========================================================================
_Bool dex_db_col_bool(int rows, int col) {
    DexDbRow _row = dex_db_row(rows);
    DexDbRow* r = &_row;

    if (r->driver == DEX_DB_DRIVER_SQLITE) {
        return sqlite3_column_int(r->sqlite_stmt, col) != 0;

#ifdef DEX_HAS_POSTGRES
    } else if (r->driver == DEX_DB_DRIVER_POSTGRES) {
        char* val = PQgetvalue(r->pg_result, r->pg_row, col);
        if (!val || val[0] == '\0') return 0;
        return (val[0] == 't' || val[0] == 'T' || val[0] == '1');
#endif

#ifdef DEX_HAS_MYSQL
    } else if (r->driver == DEX_DB_DRIVER_MYSQL) {
        if (!r->mysql_row || !r->mysql_row[col]) return 0;
        return (r->mysql_row[col][0] == '1' || r->mysql_row[col][0] == 't' || r->mysql_row[col][0] == 'T');
#endif

#ifdef DEX_HAS_MONGO
    } else if (r->driver == DEX_DB_DRIVER_MONGO) {
        bson_iter_t iter;
        if (!dex_db_mongo_iter_to(r->mongo_doc, col, &iter)) return 0;
        if (BSON_ITER_HOLDS_BOOL(&iter)) return bson_iter_bool(&iter);
        if (BSON_ITER_HOLDS_INT32(&iter)) return bson_iter_int32(&iter) != 0;
        if (BSON_ITER_HOLDS_UTF8(&iter)) {
            const char* v = bson_iter_utf8(&iter, NULL);
            return (v[0] == 't' || v[0] == 'T' || v[0] == '1');
        }
        return 0;
#endif
    }
    return 0;
}

// ==========================================================================
// dex_db_free
// ==========================================================================
void dex_db_free(int rows) {
    // Freeing a statement is finalizing it. Routing rather than rejecting means
    // a handle obtained from either place is released by the same call.
    if (rows >= DEX_DB_STMT_BASE) { dex_db_finalize(rows); return; }
    if (rows < 0 || rows >= DEX_DB_MAX_RESULTS) return;
    DexDbResult* r = &dex_db_results[rows];

    if (r->driver == DEX_DB_DRIVER_SQLITE) {
        if (r->sqlite_stmt) sqlite3_finalize(r->sqlite_stmt);
    }
#ifdef DEX_HAS_POSTGRES
    else if (r->driver == DEX_DB_DRIVER_POSTGRES) {
        if (r->piped == 2 && r->pool_conn >= 0 && r->pool_conn < DEX_DB_MAX_CONNS) {
            dex_db_pipe_collect(&dex_db_conn_at(r->pool_conn)->pg_pool);
        }
        // The connection went back at query time; only the rows are left.
        if (r->pg_result) PQclear(r->pg_result);
    }
#endif
#ifdef DEX_HAS_MYSQL
    else if (r->driver == DEX_DB_DRIVER_MYSQL) {
        if (r->mysql_result) mysql_free_result(r->mysql_result);
    }
#endif
#ifdef DEX_HAS_MONGO
    else if (r->driver == DEX_DB_DRIVER_MONGO) {
        if (r->mongo_cursor) mongoc_cursor_destroy(r->mongo_cursor);
    }
#endif
    DEX_G_MAYBLOCK(pthread_mutex_lock(&dex_db_mutex));
    memset(r, 0, sizeof(DexDbResult));
    pthread_mutex_unlock(&dex_db_mutex);
}

// ==========================================================================
// dex_db_close
// ==========================================================================
void dex_db_close(int conn) {
    if (conn < 0 || conn >= DEX_DB_MAX_CONNS) return;
    DexDbConn* c = dex_db_conn_at(conn);

    if (c->driver == DEX_DB_DRIVER_SQLITE) {
        if (c->sqlite_conn) sqlite3_close(c->sqlite_conn);
    }
#ifdef DEX_HAS_POSTGRES
    else if (c->driver == DEX_DB_DRIVER_POSTGRES) {
        DexDbPool* pool = &c->pg_pool;
        dex_db_pipe_collect(pool);
        for (int i = 0; i < pool->size; i++) {
            if (pool->connections[i]) PQfinish(pool->connections[i]);
        }
        dex_db_cache_free(pool);
        pthread_mutex_destroy(&pool->lock);
        pthread_cond_destroy(&pool->available);
    }
#endif
#ifdef DEX_HAS_MYSQL
    else if (c->driver == DEX_DB_DRIVER_MYSQL) {
        if (c->mysql_conn) mysql_close(c->mysql_conn);
    }
#endif
#ifdef DEX_HAS_MONGO
    else if (c->driver == DEX_DB_DRIVER_MONGO) {
        if (c->mongo_client) mongoc_client_destroy(c->mongo_client);
    }
#endif
    DEX_G_MAYBLOCK(pthread_mutex_lock(&dex_db_mutex));
    memset(c, 0, sizeof(DexDbConn));
    pthread_mutex_unlock(&dex_db_mutex);
}

// ==========================================================================
// dex_db_prepare — compile a SQL statement with parameter placeholders
// ==========================================================================
int dex_db_prepare(int conn, const char* sql) {
    if (conn < 0 || conn >= DEX_DB_MAX_CONNS) return -1;
    DexDbConn* c = dex_db_conn_at(conn);

    DEX_G_MAYBLOCK(pthread_mutex_lock(&dex_db_mutex));
    int slot = -1;
    for (int i = 0; i < DEX_DB_MAX_STMTS; i++) {
        if (dex_db_stmts[i].driver == DEX_DB_DRIVER_NONE) {
            slot = i;
            dex_db_stmts[i].driver = -1; // reserve
            break;
        }
    }
    pthread_mutex_unlock(&dex_db_mutex);
    if (slot < 0) return -1;

    if (c->driver == DEX_DB_DRIVER_SQLITE) {
        sqlite3_stmt* stmt = NULL;
        int rc = sqlite3_prepare_v2(c->sqlite_conn, sql, -1, &stmt, NULL);
        if (rc != SQLITE_OK) {
            DEX_G_MAYBLOCK(pthread_mutex_lock(&dex_db_mutex));
            memset(&dex_db_stmts[slot], 0, sizeof(DexDbStmt));
            pthread_mutex_unlock(&dex_db_mutex);
            return -1;
        }
        DEX_G_MAYBLOCK(pthread_mutex_lock(&dex_db_mutex));
        dex_db_stmts[slot].driver = DEX_DB_DRIVER_SQLITE;
        dex_db_stmts[slot].conn_slot = conn;
        dex_db_stmts[slot].sqlite_stmt = stmt;
        pthread_mutex_unlock(&dex_db_mutex);
        return DEX_DB_STMT_BASE + slot;

#ifdef DEX_HAS_POSTGRES
    } else if (c->driver == DEX_DB_DRIVER_POSTGRES) {
        // The statement is not tied to one connection: it is prepared on
        // whichever pool entry ends up running it, and again after that entry
        // reconnects. Preparing once here is what turns a bad statement into an
        // error from prepare() rather than from the first step().
        DexDbPool* pool = &c->pg_pool;
        int entry = dex_db_pool_acquire(pool);
        if (entry < 0) {
            DEX_G_MAYBLOCK(pthread_mutex_lock(&dex_db_mutex));
            memset(&dex_db_stmts[slot], 0, sizeof(DexDbStmt));
            pthread_mutex_unlock(&dex_db_mutex);
            return -1;
        }

        // A statement the entry's cache can hold is prepared once per
        // connection and kept, so running it again costs one round trip, not
        // a prepare, an execute and a DEALLOCATE.
        int cached = dex_db_stmt_cache_on() && dex_db_cacheable(sql) &&
                     PQtransactionStatus(pool->connections[entry]) == PQTRANS_IDLE;
        PGresult* res = NULL;
        if (cached) {
            res = dex_db_pg_cache_prepare(pool, entry, sql);
            dex_db_pg_note(res, res == NULL);
        } else {
            dex_db_pg_name_stmt(&dex_db_stmts[slot]);
            res = DEX_G_BLOCKING(PQprepare(pool->connections[entry], dex_db_stmts[slot].pg_stmt_name, sql, 0, NULL));
            dex_db_pg_note(res, PQresultStatus(res) == PGRES_COMMAND_OK);
            if (PQresultStatus(res) == PGRES_COMMAND_OK) {
                PQclear(res);
                res = NULL;
            }
        }
        if (res) {
            fprintf(stderr, "db.prepare error: %s", PQerrorMessage(pool->connections[entry]));
            PQclear(res);
            dex_db_pool_release(pool, entry);
            DEX_G_MAYBLOCK(pthread_mutex_lock(&dex_db_mutex));
            memset(&dex_db_stmts[slot], 0, sizeof(DexDbStmt));
            pthread_mutex_unlock(&dex_db_mutex);
            return -1;
        }
        unsigned int prepared_at = pool->generation[entry];
        dex_db_pool_release(pool, entry);

        DEX_G_MAYBLOCK(pthread_mutex_lock(&dex_db_mutex));
        dex_db_stmts[slot].driver = DEX_DB_DRIVER_POSTGRES;
        dex_db_stmts[slot].conn_slot = conn;
        dex_db_stmts[slot].pg_cached = cached;
        memset(dex_db_stmts[slot].prepared_gen, 0, sizeof(dex_db_stmts[slot].prepared_gen));
        if (!cached) dex_db_stmts[slot].prepared_gen[entry] = prepared_at;
        dex_db_stmts[slot].pg_sql = dex_xstrdup(sql);
        dex_db_stmts[slot].pg_param_count = 0;
        dex_db_stmts[slot].pg_param_cap = 8;
        dex_db_stmts[slot].pg_param_values = (char**)dex_xcalloc(8, sizeof(char*));
        dex_db_stmts[slot].pg_param_lengths = (int*)dex_xcalloc(8, sizeof(int));
        dex_db_stmts[slot].pg_result = NULL;
        dex_db_stmts[slot].pg_current_row = 0;
        dex_db_stmts[slot].pg_num_rows = 0;
        pthread_mutex_unlock(&dex_db_mutex);
        return DEX_DB_STMT_BASE + slot;
#endif

#ifdef DEX_HAS_MYSQL
    } else if (c->driver == DEX_DB_DRIVER_MYSQL) {
        MYSQL_STMT* stmt = mysql_stmt_init(c->mysql_conn);
        if (!stmt) {
            DEX_G_MAYBLOCK(pthread_mutex_lock(&dex_db_mutex));
            memset(&dex_db_stmts[slot], 0, sizeof(DexDbStmt));
            pthread_mutex_unlock(&dex_db_mutex);
            return -1;
        }
        if (mysql_stmt_prepare(stmt, sql, strlen(sql)) != 0) {
            mysql_stmt_close(stmt);
            DEX_G_MAYBLOCK(pthread_mutex_lock(&dex_db_mutex));
            memset(&dex_db_stmts[slot], 0, sizeof(DexDbStmt));
            pthread_mutex_unlock(&dex_db_mutex);
            return -1;
        }
        DEX_G_MAYBLOCK(pthread_mutex_lock(&dex_db_mutex));
        dex_db_stmts[slot].driver = DEX_DB_DRIVER_MYSQL;
        dex_db_stmts[slot].conn_slot = conn;
        dex_db_stmts[slot].mysql_stmt = stmt;
        pthread_mutex_unlock(&dex_db_mutex);
        return DEX_DB_STMT_BASE + slot;
#endif
    }

    // Unsupported driver
    DEX_G_MAYBLOCK(pthread_mutex_lock(&dex_db_mutex));
    memset(&dex_db_stmts[slot], 0, sizeof(DexDbStmt));
    pthread_mutex_unlock(&dex_db_mutex);
    return -1;
}

#ifdef DEX_HAS_POSTGRES
static int dex_db_pg_param_slot(DexDbStmt* s, int idx) {
    if (idx < 1 || idx > 65535) return -1;
    int pidx = idx - 1;
    if (pidx >= s->pg_param_cap) {
        int old_cap = s->pg_param_cap;
        int cap = old_cap;
        while (pidx >= cap) cap *= 2;
        s->pg_param_values = (char**)dex_xrealloc(s->pg_param_values, cap * sizeof(char*));
        s->pg_param_lengths = (int*)dex_xrealloc(s->pg_param_lengths, cap * sizeof(int));
        memset(s->pg_param_values + old_cap, 0, (cap - old_cap) * sizeof(char*));
        memset(s->pg_param_lengths + old_cap, 0, (cap - old_cap) * sizeof(int));
        s->pg_param_cap = cap;
    }
    if (pidx >= s->pg_param_count) s->pg_param_count = pidx + 1;
    return pidx;
}
#endif

#ifdef DEX_HAS_MYSQL
static DexDbMyParam* dex_db_my_param(DexDbStmt* s, int idx) {
    if (idx < 1 || idx > 65535) return NULL;
    if (idx > s->my_param_cap) {
        int cap = s->my_param_cap ? s->my_param_cap : 8;
        while (idx > cap) cap *= 2;
        s->my_params = (DexDbMyParam*)dex_xrealloc(s->my_params, cap * sizeof(DexDbMyParam));
        memset(s->my_params + s->my_param_cap, 0, (cap - s->my_param_cap) * sizeof(DexDbMyParam));
        s->my_param_cap = cap;
    }
    DexDbMyParam* p = &s->my_params[idx - 1];
    free(p->s);
    memset(p, 0, sizeof(*p));
    return p;
}

static void dex_db_my_clear_params(DexDbStmt* s) {
    for (int i = 0; i < s->my_param_cap; i++) {
        free(s->my_params[i].s);
        memset(&s->my_params[i], 0, sizeof(DexDbMyParam));
    }
}

static void dex_db_my_clear_result(DexDbStmt* s) {
    if (s->my_executed && s->mysql_stmt) mysql_stmt_free_result(s->mysql_stmt);
    for (int i = 0; i < s->my_cols; i++) free(s->my_bufs[i]);
    free(s->my_binds);
    free(s->my_bufs);
    free(s->my_sizes);
    free(s->my_lengths);
    free(s->my_nulls);
    free(s->my_row);
    s->my_binds = NULL;
    s->my_bufs = NULL;
    s->my_sizes = NULL;
    s->my_lengths = NULL;
    s->my_nulls = NULL;
    s->my_row = NULL;
    s->my_cols = 0;
    s->my_executed = 0;
    s->my_done = 0;
    s->my_affected = 0;
}

// Runs the statement with its bound values and binds its result columns as
// text. 0 when MySQL rejects it.
static int dex_db_my_execute(DexDbStmt* s) {
    MYSQL_STMT* stmt = s->mysql_stmt;
    s->my_executed = 1;
    s->my_done = 1;

    unsigned long nparams = mysql_stmt_param_count(stmt);
    MYSQL_BIND* pb = nparams ? (MYSQL_BIND*)dex_xcalloc(nparams, sizeof(MYSQL_BIND)) : NULL;
    for (unsigned long i = 0; i < nparams; i++) {
        DexDbMyParam* p = (int)i < s->my_param_cap ? &s->my_params[i] : NULL;
        if (!p || p->type == 0) {
            pb[i].buffer_type = MYSQL_TYPE_NULL;
        } else if (p->type == 1) {
            pb[i].buffer_type = MYSQL_TYPE_LONGLONG;
            pb[i].buffer = &p->i;
        } else if (p->type == 2) {
            pb[i].buffer_type = MYSQL_TYPE_DOUBLE;
            pb[i].buffer = &p->d;
        } else {
            pb[i].buffer_type = MYSQL_TYPE_STRING;
            pb[i].buffer = p->s;
            pb[i].buffer_length = p->len;
            pb[i].length = &p->len;
        }
    }
    if (nparams && mysql_stmt_bind_param(stmt, pb)) {
        fprintf(stderr, "db.step error: %s\n", mysql_stmt_error(stmt));
        free(pb);
        return 0;
    }

    dex_my_bool update = 1;
    mysql_stmt_attr_set(stmt, STMT_ATTR_UPDATE_MAX_LENGTH, &update);
    if (DEX_G_BLOCKING(mysql_stmt_execute(stmt))) {
        dex_db_mysql_note(mysql_stmt_errno(stmt), mysql_stmt_sqlstate(stmt), mysql_stmt_error(stmt));
        free(pb);
        return 0;
    }
    dex_db_mysql_note(0, NULL, NULL);
    free(pb);
    s->my_affected = (long)mysql_stmt_affected_rows(stmt);

    MYSQL_RES* meta = mysql_stmt_result_metadata(stmt);
    if (!meta) return 1;
    // Stored, so max_length gives each column's widest value for its buffer.
    if (mysql_stmt_store_result(stmt)) {
        fprintf(stderr, "db.step error: %s\n", mysql_stmt_error(stmt));
        mysql_free_result(meta);
        return 0;
    }

    int n = (int)mysql_num_fields(meta);
    MYSQL_FIELD* fields = mysql_fetch_fields(meta);
    s->my_cols = n;
    s->my_binds = (MYSQL_BIND*)dex_xcalloc(n, sizeof(MYSQL_BIND));
    s->my_bufs = (char**)dex_xcalloc(n, sizeof(char*));
    s->my_sizes = (unsigned long*)dex_xcalloc(n, sizeof(unsigned long));
    s->my_lengths = (unsigned long*)dex_xcalloc(n, sizeof(unsigned long));
    s->my_nulls = (dex_my_bool*)dex_xcalloc(n, sizeof(dex_my_bool));
    s->my_row = (char**)dex_xcalloc(n, sizeof(char*));
    for (int i = 0; i < n; i++) {
        unsigned long size = fields[i].max_length + 1;
        if (size < 64) size = 64;
        s->my_sizes[i] = size;
        s->my_bufs[i] = (char*)dex_xmalloc(size);
        s->my_binds[i].buffer_type = MYSQL_TYPE_STRING;
        s->my_binds[i].buffer = s->my_bufs[i];
        s->my_binds[i].buffer_length = size;
        s->my_binds[i].length = &s->my_lengths[i];
        s->my_binds[i].is_null = &s->my_nulls[i];
    }
    mysql_free_result(meta);
    if (mysql_stmt_bind_result(stmt, s->my_binds)) {
        fprintf(stderr, "db.step error: %s\n", mysql_stmt_error(stmt));
        return 0;
    }
    s->my_done = 0;
    return 1;
}

static _Bool dex_db_my_fetch(DexDbStmt* s) {
    if (!s->my_executed && !dex_db_my_execute(s)) return 0;
    if (s->my_done) return 0;
    int rc = mysql_stmt_fetch(s->mysql_stmt);
    if (rc != 0 && rc != MYSQL_DATA_TRUNCATED) {
        s->my_done = 1;
        return 0;
    }
    for (int i = 0; i < s->my_cols; i++) {
        if (s->my_nulls[i]) {
            s->my_row[i] = NULL;
            continue;
        }
        // A value wider than its buffer is read again whole.
        if (s->my_lengths[i] >= s->my_sizes[i]) {
            s->my_sizes[i] = s->my_lengths[i] + 1;
            s->my_bufs[i] = (char*)dex_xrealloc(s->my_bufs[i], s->my_sizes[i]);
            MYSQL_BIND one;
            memset(&one, 0, sizeof(one));
            one.buffer_type = MYSQL_TYPE_STRING;
            one.buffer = s->my_bufs[i];
            one.buffer_length = s->my_sizes[i];
            one.length = &s->my_lengths[i];
            mysql_stmt_fetch_column(s->mysql_stmt, &one, i, 0);
            s->my_binds[i].buffer = s->my_bufs[i];
            s->my_binds[i].buffer_length = s->my_sizes[i];
        }
        s->my_bufs[i][s->my_lengths[i]] = '\0';
        s->my_row[i] = s->my_bufs[i];
    }
    return 1;
}
#endif

// ==========================================================================
// dex_db_bind_int
// ==========================================================================
void dex_db_bind_int(int stmt_id, int idx, int val) {
    int _slot = dex_db_stmt_slot(stmt_id);
    if (_slot < 0) return;
    DexDbStmt* s = &dex_db_stmts[_slot];

    if (s->driver == DEX_DB_DRIVER_SQLITE) {
        sqlite3_bind_int(s->sqlite_stmt, idx, val);
#ifdef DEX_HAS_POSTGRES
    } else if (s->driver == DEX_DB_DRIVER_POSTGRES) {
        int pidx = dex_db_pg_param_slot(s, idx);
        if (pidx < 0) return;
        char buf[32];
        snprintf(buf, sizeof(buf), "%d", val);
        free(s->pg_param_values[pidx]);
        s->pg_param_values[pidx] = dex_xstrdup(buf);
        s->pg_param_lengths[pidx] = (int)strlen(buf);
#endif
#ifdef DEX_HAS_MYSQL
    } else if (s->driver == DEX_DB_DRIVER_MYSQL) {
        DexDbMyParam* p = dex_db_my_param(s, idx);
        if (!p) return;
        p->type = 1;
        p->i = val;
#endif
    }
}

// ==========================================================================
// dex_db_bind_long
//
// The 64-bit bind. dex_db_bind_int truncates past 2^31, and an id read back
// through db.col arrives as a long for exactly that reason — binding one as an
// int would silently match a different row rather than no row.
// ==========================================================================
void dex_db_bind_long(int stmt_id, int idx, long val) {
    int _slot = dex_db_stmt_slot(stmt_id);
    if (_slot < 0) return;
    DexDbStmt* s = &dex_db_stmts[_slot];

    if (s->driver == DEX_DB_DRIVER_SQLITE) {
        sqlite3_bind_int64(s->sqlite_stmt, idx, (sqlite3_int64)val);
#ifdef DEX_HAS_POSTGRES
    } else if (s->driver == DEX_DB_DRIVER_POSTGRES) {
        int pidx = dex_db_pg_param_slot(s, idx);
        if (pidx < 0) return;
        char buf[32];
        snprintf(buf, sizeof(buf), "%ld", val);
        free(s->pg_param_values[pidx]);
        s->pg_param_values[pidx] = dex_xstrdup(buf);
        s->pg_param_lengths[pidx] = (int)strlen(buf);
#endif
#ifdef DEX_HAS_MYSQL
    } else if (s->driver == DEX_DB_DRIVER_MYSQL) {
        DexDbMyParam* p = dex_db_my_param(s, idx);
        if (!p) return;
        p->type = 1;
        p->i = val;
#endif
    }
}

// ==========================================================================
// dex_db_bind_double
// ==========================================================================
void dex_db_bind_double(int stmt_id, int idx, double val) {
    int _slot = dex_db_stmt_slot(stmt_id);
    if (_slot < 0) return;
    DexDbStmt* s = &dex_db_stmts[_slot];

    if (s->driver == DEX_DB_DRIVER_SQLITE) {
        sqlite3_bind_double(s->sqlite_stmt, idx, val);
#ifdef DEX_HAS_POSTGRES
    } else if (s->driver == DEX_DB_DRIVER_POSTGRES) {
        int pidx = dex_db_pg_param_slot(s, idx);
        if (pidx < 0) return;
        char buf[64];
        /* Postgres spells the non-finite values its own way. */
        if (val != val) snprintf(buf, sizeof(buf), "NaN");
        else if (val - val != 0) snprintf(buf, sizeof(buf), val > 0 ? "Infinity" : "-Infinity");
        else dex_fmt_double(buf, sizeof(buf), val);
        free(s->pg_param_values[pidx]);
        s->pg_param_values[pidx] = dex_xstrdup(buf);
        s->pg_param_lengths[pidx] = (int)strlen(buf);
#endif
#ifdef DEX_HAS_MYSQL
    } else if (s->driver == DEX_DB_DRIVER_MYSQL) {
        DexDbMyParam* p = dex_db_my_param(s, idx);
        if (!p) return;
        p->type = 2;
        p->d = val;
#endif
    }
}

// ==========================================================================
// dex_db_bind_str
// ==========================================================================
void dex_db_bind_str(int stmt_id, int idx, const char* val) {
    int _slot = dex_db_stmt_slot(stmt_id);
    if (_slot < 0) return;
    DexDbStmt* s = &dex_db_stmts[_slot];

    if (s->driver == DEX_DB_DRIVER_SQLITE) {
        sqlite3_bind_text(s->sqlite_stmt, idx, val, -1, SQLITE_TRANSIENT);
#ifdef DEX_HAS_POSTGRES
    } else if (s->driver == DEX_DB_DRIVER_POSTGRES) {
        int pidx = dex_db_pg_param_slot(s, idx);
        if (pidx < 0) return;
        free(s->pg_param_values[pidx]);
        s->pg_param_values[pidx] = dex_xstrdup(val);
        s->pg_param_lengths[pidx] = (int)strlen(val);
#endif
#ifdef DEX_HAS_MYSQL
    } else if (s->driver == DEX_DB_DRIVER_MYSQL) {
        DexDbMyParam* p = dex_db_my_param(s, idx);
        if (!p) return;
        p->type = 3;
        p->s = dex_xstrdup(val ? val : "");
        p->len = (unsigned long)strlen(p->s);
#endif
    }
}

void dex_db_bind_null(int stmt_id, int idx) {
    int _slot = dex_db_stmt_slot(stmt_id);
    if (_slot < 0) return;
    DexDbStmt* s = &dex_db_stmts[_slot];

    if (s->driver == DEX_DB_DRIVER_SQLITE) {
        sqlite3_bind_null(s->sqlite_stmt, idx);
#ifdef DEX_HAS_POSTGRES
    } else if (s->driver == DEX_DB_DRIVER_POSTGRES) {
        int pidx = dex_db_pg_param_slot(s, idx);
        if (pidx < 0) return;
        free(s->pg_param_values[pidx]);
        s->pg_param_values[pidx] = NULL;
        s->pg_param_lengths[pidx] = 0;
#endif
#ifdef DEX_HAS_MYSQL
    } else if (s->driver == DEX_DB_DRIVER_MYSQL) {
        dex_db_my_param(s, idx);
#endif
    }
}

// ==========================================================================
// dex_db_step — execute one step of a prepared statement
// Returns 1 if a row is available (SQLITE_ROW), 0 otherwise (SQLITE_DONE)
// ==========================================================================
_Bool dex_db_step(int stmt_id) {
    int _slot = dex_db_stmt_slot(stmt_id);
    if (_slot < 0) return 0;
    DexDbStmt* s = &dex_db_stmts[_slot];

    if (s->driver == DEX_DB_DRIVER_SQLITE) {
        if (s->sqlite_done) return 0;
        int rc = DEX_G_MAYBLOCK(sqlite3_step(s->sqlite_stmt));
        dex_db_sqlite_note(sqlite3_db_handle(s->sqlite_stmt), rc);
        if (rc == SQLITE_ROW) return 1;
        s->sqlite_done = 1;
        return 0;
#ifdef DEX_HAS_POSTGRES
    } else if (s->driver == DEX_DB_DRIVER_POSTGRES) {
        // First call after bind: execute the prepared statement. The connection
        // is borrowed for the duration — libpq allows one thread per PGconn,
        // and this used to run on connections[0] no matter who else held it.
        if (!s->pg_result) {
            if (s->conn_slot < 0 || s->conn_slot >= DEX_DB_MAX_CONNS) return 0;
            DexDbPool* pool = &dex_db_conn_at(s->conn_slot)->pg_pool;
            int entry = dex_db_pool_acquire(pool);
            if (entry < 0) { dex_db_pg_note(NULL, 0); return 0; }

            int ran = 0;
            if (s->pg_cached) {
                for (int attempt = 0; attempt < 2; attempt++) {
                    PGresult* res = dex_db_pg_exec_cached(pool, entry, s->pg_sql, s->pg_param_count,
                        (const char**)s->pg_param_values);
                    // NULL: the entry is inside a transaction, where the cache
                    // stands aside; the statement is prepared by name below.
                    if (!res) break;
                    ran = 1;
                    ExecStatusType st = PQresultStatus(res);
                    dex_db_pg_note(res, st == PGRES_TUPLES_OK || st == PGRES_COMMAND_OK);
                    if (st == PGRES_TUPLES_OK || st == PGRES_COMMAND_OK) {
                        s->pg_result = res;
                        break;
                    }
                    int broken = dex_db_pg_broken(pool->connections[entry]);
                    if (!broken && !dex_db_constraint_failed()) {
                        fprintf(stderr, "db.step error: %s", PQerrorMessage(pool->connections[entry]));
                    }
                    PQclear(res);
                    if (!broken || attempt == 1) break;
                    if (!dex_db_pg_revive(pool, entry)) break;
                }
                if (!ran) dex_db_pg_name_stmt(s);
            }

            for (int attempt = 0; attempt < 2 && !ran; attempt++) {
                PGconn* pg = pool->connections[entry];

                // This connection has either never carried the statement or has
                // reconnected since it did, and a reconnect takes the server's
                // copy with it.
                if (s->prepared_gen[entry] != pool->generation[entry]) {
                    PGresult* pr = DEX_G_BLOCKING(PQprepare(pg, s->pg_stmt_name, s->pg_sql, 0, NULL));
                    dex_db_pg_note(pr, PQresultStatus(pr) == PGRES_COMMAND_OK);
                    if (PQresultStatus(pr) != PGRES_COMMAND_OK) {
                        int broken = dex_db_pg_broken(pg);
                        if (!broken) {
                            fprintf(stderr, "db.step prepare error: %s", PQerrorMessage(pg));
                        }
                        PQclear(pr);
                        if (!broken || attempt == 1) break;
                        if (!dex_db_pg_revive(pool, entry)) break;
                        continue;
                    }
                    PQclear(pr);
                    s->prepared_gen[entry] = pool->generation[entry];
                }

                s->pg_result = DEX_G_BLOCKING(PQexecPrepared(pg, s->pg_stmt_name,
                    s->pg_param_count, (const char* const*)s->pg_param_values,
                    s->pg_param_lengths, NULL, 0));
                ExecStatusType st = PQresultStatus(s->pg_result);
                dex_db_pg_note(s->pg_result, st == PGRES_TUPLES_OK || st == PGRES_COMMAND_OK);
                if (st == PGRES_TUPLES_OK || st == PGRES_COMMAND_OK) break;

                int broken = dex_db_pg_broken(pg);
                if (!broken && !dex_db_constraint_failed()) {
                    fprintf(stderr, "db.step error: %s", PQerrorMessage(pg));
                }
                PQclear(s->pg_result);
                s->pg_result = NULL;
                if (!broken || attempt == 1) break;
                if (!dex_db_pg_revive(pool, entry)) break;
            }

            // As in query(), the rows outlive the connection they came from.
            dex_db_pool_release(pool, entry);

            if (!s->pg_result) return 0;
            if (PQresultStatus(s->pg_result) == PGRES_COMMAND_OK) {
                s->pg_num_rows = 0;
                s->pg_current_row = 0;
                return 0;
            }
            s->pg_num_rows = PQntuples(s->pg_result);
            s->pg_current_row = 0;
        }
        if (s->pg_current_row < s->pg_num_rows) {
            s->pg_current_row++;
            return 1;
        }
        return 0;
#endif
#ifdef DEX_HAS_MYSQL
    } else if (s->driver == DEX_DB_DRIVER_MYSQL) {
        return dex_db_my_fetch(s);
#endif
    }
    return 0;
}

int dex_db_affected(int stmt_id) {
#ifdef DEX_HAS_POSTGRES
    if (stmt_id >= 0 && stmt_id < DEX_DB_MAX_RESULTS) {
        DexDbResult* r = &dex_db_results[stmt_id];
        if (r->driver != DEX_DB_DRIVER_POSTGRES) return 0;
        dex_db_result_settle(r);
        if (!r->pg_result) return 0;
        const char* n = PQcmdTuples(r->pg_result);
        return (n && n[0] != '\0') ? dex_parse_int(n) : 0;
    }
#endif
    int _slot = dex_db_stmt_slot(stmt_id);
    if (_slot < 0) return 0;
    DexDbStmt* s = &dex_db_stmts[_slot];
    if (s->driver == DEX_DB_DRIVER_SQLITE) {
        if (s->conn_slot < 0 || s->conn_slot >= DEX_DB_MAX_CONNS) return 0;
        sqlite3* c = dex_db_conn_at(s->conn_slot)->sqlite_conn;
        return c ? sqlite3_changes(c) : 0;
#ifdef DEX_HAS_POSTGRES
    } else if (s->driver == DEX_DB_DRIVER_POSTGRES) {
        if (!s->pg_result) return 0;
        const char* n = PQcmdTuples(s->pg_result);
        return (n && n[0] != '\0') ? dex_parse_int(n) : 0;
#endif
#ifdef DEX_HAS_MYSQL
    } else if (s->driver == DEX_DB_DRIVER_MYSQL) {
        return s->my_affected > 0 ? (int)s->my_affected : 0;
#endif
    }
    return 0;
}

#ifdef DEX_HAS_POSTGRES
static int dex_db_pipe_wait(PGconn* pg, short events) {
    struct pollfd p;
    p.fd = PQsocket(pg);
    p.events = events;
    p.revents = 0;
    if (p.fd < 0) return 0;
    for (;;) {
        int n = poll(&p, 1, -1);
        if (n > 0) return 1;
        if (n < 0 && errno != EINTR) return 0;
    }
}

static int dex_db_pipe_flush(PGconn* pg) {
    for (;;) {
        int f = PQflush(pg);
        if (f == 0) return 1;
        if (f < 0) return 0;
        if (!dex_db_pipe_wait(pg, POLLIN | POLLOUT)) return 0;
        if (!PQconsumeInput(pg)) return 0;
    }
}

static PGresult* dex_db_pipe_next(PGconn* pg, int* ok) {
    while (PQisBusy(pg)) {
        if (!dex_db_pipe_wait(pg, POLLIN) || !PQconsumeInput(pg)) {
            *ok = 0;
            return NULL;
        }
    }
    return PQgetResult(pg);
}

static void dex_db_pipe_collect(DexDbPool* pool) {
    if (!pool->pipe_active) return;
    int entry = pool->pipe_entry;
    PGconn* pg = pool->connections[entry];
    int ok = dex_db_pipe_flush(pg);
    for (int i = 0; i < pool->pipe_count; i++) {
        /* A statement's result counts only once the ReadyForQuery of its own
         * Sync has arrived (PGRES_PIPELINE_SYNC): its implicit transaction
         * commits at the Sync, and can still fail there after CommandComplete,
         * for instance on a deferred constraint. An error anywhere before the
         * Sync replaces the result; no Sync at all leaves none, which reads as
         * a failed statement (08006). Two NULLs in a row with nothing pending
         * mean the pipeline ran dry before the Sync this item expects. */
        PGresult* first = NULL;
        int failed = 0, synced = 0, idle = 0;
        while (ok) {
            PGresult* got = dex_db_pipe_next(pg, &ok);
            if (!ok) break;
            if (!got) {
                if (++idle >= 2) { ok = 0; break; }
                continue;
            }
            idle = 0;
            ExecStatusType st = PQresultStatus(got);
            if (st == PGRES_PIPELINE_SYNC) {
                PQclear(got);
                synced = 1;
                break;
            }
            if (!failed && (st == PGRES_FATAL_ERROR || st == PGRES_PIPELINE_ABORTED)) {
                if (first) PQclear(first);
                first = got;
                failed = 1;
            } else if (!first) {
                first = got;
            } else {
                PQclear(got);
            }
        }
        if (!synced) {
            if (first) PQclear(first);
            first = NULL;
            ok = 0;
        }
        int slot = pool->pipe_items[i];
        if (slot < 0 || dex_db_results[slot].driver != DEX_DB_DRIVER_POSTGRES || dex_db_results[slot].piped != 2) {
            if (first) PQclear(first);
            continue;
        }
        DexDbResult* r = &dex_db_results[slot];
        r->pg_result = first;
        r->pg_row = -1;
        r->pg_nrows = (first && PQresultStatus(first) == PGRES_TUPLES_OK) ? PQntuples(first) : 0;
        r->piped = 1;
    }
    pool->pipe_active = 0;
    pool->pipe_count = 0;
    if (!ok || !PQexitPipelineMode(pg)) {
        PQreset(pg);
        pool->generation[entry]++;
    }
    PQsetnonblocking(pg, 0);
    dex_db_pool_release(pool, entry);
}

static void dex_db_result_settle(DexDbResult* r) {
    if (r->driver != DEX_DB_DRIVER_POSTGRES || !r->piped) return;
    if (r->piped == 2 && r->pool_conn >= 0 && r->pool_conn < DEX_DB_MAX_CONNS) {
        dex_db_pipe_collect(&dex_db_conn_at(r->pool_conn)->pg_pool);
    }
    if (r->piped == 2) {
        r->pg_result = NULL;
        r->pg_row = -1;
        r->pg_nrows = 0;
    }
    ExecStatusType st = r->pg_result ? PQresultStatus(r->pg_result) : PGRES_FATAL_ERROR;
    dex_db_pg_note(r->pg_result, st == PGRES_TUPLES_OK || st == PGRES_COMMAND_OK);
    r->piped = 0;
}

static void dex_db_pg_clear_params(DexDbStmt* s) {
    for (int i = 0; i < s->pg_param_count; i++) {
        free(s->pg_param_values[i]);
        s->pg_param_values[i] = NULL;
    }
    s->pg_param_count = 0;
}
#endif

int dex_db_send(int stmt_id) {
    int _slot = dex_db_stmt_slot(stmt_id);
    if (_slot < 0) return -1;
    DexDbStmt* s = &dex_db_stmts[_slot];
#ifdef DEX_HAS_POSTGRES
    if (s->driver == DEX_DB_DRIVER_POSTGRES) {
        if (s->conn_slot < 0 || s->conn_slot >= DEX_DB_MAX_CONNS) return -1;
        DexDbPool* pool = &dex_db_conn_at(s->conn_slot)->pg_pool;
        if (pool->pipe_active && pool->pipe_count + 2 > DEX_DB_PIPE_MAX) dex_db_pipe_collect(pool);

        int rslot = dex_db_result_reserve();
        if (rslot < 0) {
            dex_db_pg_clear_params(s);
            dex_db_pg_note(NULL, 0);
            return -1;
        }

        if (!pool->pipe_active) {
            int entry = dex_db_pool_acquire(pool);
            if (entry < 0 || !PQenterPipelineMode(pool->connections[entry])) {
                if (entry >= 0) dex_db_pool_release(pool, entry);
                DEX_G_MAYBLOCK(pthread_mutex_lock(&dex_db_mutex));
                memset(&dex_db_results[rslot], 0, sizeof(DexDbResult));
                pthread_mutex_unlock(&dex_db_mutex);
                dex_db_pg_clear_params(s);
                dex_db_pg_note(NULL, 0);
                return -1;
            }
            PQsetnonblocking(pool->connections[entry], 1);
            pool->pipe_active = 1;
            pool->pipe_entry = entry;
            pool->pipe_count = 0;
        }

        int entry = pool->pipe_entry;
        PGconn* pg = pool->connections[entry];
        int sent = 1;
        dex_db_pg_name_stmt(s);
        if (s->prepared_gen[entry] != pool->generation[entry]) {
            sent = PQsendPrepare(pg, s->pg_stmt_name, s->pg_sql, 0, NULL) && PQpipelineSync(pg);
            if (sent) {
                pool->pipe_items[pool->pipe_count++] = -1;
                s->prepared_gen[entry] = pool->generation[entry];
            }
        }
        if (sent) {
            sent = PQsendQueryPrepared(pg, s->pg_stmt_name, s->pg_param_count,
                (const char* const*)s->pg_param_values, s->pg_param_lengths, NULL, 0) && PQpipelineSync(pg);
        }
        dex_db_pg_clear_params(s);

        DEX_G_MAYBLOCK(pthread_mutex_lock(&dex_db_mutex));
        memset(&dex_db_results[rslot], 0, sizeof(DexDbResult));
        dex_db_results[rslot].driver = DEX_DB_DRIVER_POSTGRES;
        dex_db_results[rslot].pg_row = -1;
        dex_db_results[rslot].pool_entry = -1;
        dex_db_results[rslot].pool_conn = s->conn_slot;
        dex_db_results[rslot].piped = 2;
        pthread_mutex_unlock(&dex_db_mutex);
        if (sent) {
            pool->pipe_items[pool->pipe_count++] = rslot;
        } else {
            dex_db_pipe_collect(pool);
        }
        return rslot;
    }
#endif
    fprintf(stderr, "db.send: only Postgres statements can be sent\n");
    return -1;
}

// ==========================================================================
// dex_db_reset — reset a prepared statement for re-execution with new bindings
// ==========================================================================
void dex_db_reset(int stmt_id) {
    int _slot = dex_db_stmt_slot(stmt_id);
    if (_slot < 0) return;
    DexDbStmt* s = &dex_db_stmts[_slot];

    if (s->driver == DEX_DB_DRIVER_SQLITE) {
        sqlite3_reset(s->sqlite_stmt);
        int nparams = sqlite3_bind_parameter_count(s->sqlite_stmt);
        for (int i = 1; i <= nparams; i++) sqlite3_bind_null(s->sqlite_stmt, i);
        s->sqlite_done = 0;
#ifdef DEX_HAS_POSTGRES
    } else if (s->driver == DEX_DB_DRIVER_POSTGRES) {
        if (s->pg_result) {
            PQclear(s->pg_result);
            s->pg_result = NULL;
        }
        s->pg_current_row = 0;
        s->pg_num_rows = 0;
        for (int i = 0; i < s->pg_param_count; i++) {
            free(s->pg_param_values[i]);
            s->pg_param_values[i] = NULL;
        }
        s->pg_param_count = 0;
#endif
#ifdef DEX_HAS_MYSQL
    } else if (s->driver == DEX_DB_DRIVER_MYSQL) {
        dex_db_my_clear_result(s);
        if (s->mysql_stmt) mysql_stmt_reset(s->mysql_stmt);
        dex_db_my_clear_params(s);
#endif
    }
}

// ==========================================================================
// dex_db_finalize — destroy a prepared statement and release the slot
// ==========================================================================
void dex_db_finalize(int stmt_id) {
    int _slot = dex_db_stmt_slot(stmt_id);
    if (_slot < 0) return;
    DexDbStmt* s = &dex_db_stmts[_slot];

    if (s->driver == DEX_DB_DRIVER_SQLITE) {
        if (s->sqlite_stmt) sqlite3_finalize(s->sqlite_stmt);
    }
#ifdef DEX_HAS_POSTGRES
    else if (s->driver == DEX_DB_DRIVER_POSTGRES) {
        if (s->pg_result) PQclear(s->pg_result);
        for (int i = 0; i < s->pg_param_count; i++) free(s->pg_param_values[i]);
        free(s->pg_param_values);
        free(s->pg_param_lengths);
        // Deallocate on every connection that still carries it. Statement
        // names are never reused, so anything missed here is only wasted memory
        // on the server until that connection is recycled.
        if (s->conn_slot >= 0 && s->conn_slot < DEX_DB_MAX_CONNS) {
            DexDbPool* pool = &dex_db_conn_at(s->conn_slot)->pg_pool;
            char dealloc[96];
            snprintf(dealloc, sizeof(dealloc), "DEALLOCATE %s", s->pg_stmt_name);
            for (int i = 0; i < pool->size; i++) {
                if (s->prepared_gen[i] == 0) continue;
                if (!dex_db_pool_acquire_entry(pool, i)) continue;
                // Still the same socket it was prepared on, and still up: a
                // reconnect already took the server's copy with it.
                if (s->prepared_gen[i] == pool->generation[i] &&
                    !dex_db_pg_broken(pool->connections[i])) {
                    PGresult* res = DEX_G_BLOCKING(PQexec(pool->connections[i], dealloc));
                    if (res) PQclear(res);
                }
                s->prepared_gen[i] = 0;
                dex_db_pool_release(pool, i);
            }
        }
        if (s->pg_sql) free(s->pg_sql);
    }
#endif
#ifdef DEX_HAS_MYSQL
    else if (s->driver == DEX_DB_DRIVER_MYSQL) {
        dex_db_my_clear_result(s);
        dex_db_my_clear_params(s);
        free(s->my_params);
        if (s->mysql_stmt) mysql_stmt_close(s->mysql_stmt);
    }
#endif
    DEX_G_MAYBLOCK(pthread_mutex_lock(&dex_db_mutex));
    memset(s, 0, sizeof(DexDbStmt));
    pthread_mutex_unlock(&dex_db_mutex);
}

// ==========================================================================
// Bound parameters
//
// dex_db_query_params / dex_db_exec_params send the statement and its values
// to Postgres separately, through PQexecParams. The server never parses the
// values as SQL, so a quote, a semicolon or a comment marker inside one is
// data and cannot become syntax. This is the difference between escaping —
// which is a correctness argument you have to keep winning — and binding,
// which removes the question.
//
// Placeholders are Postgres's own $1, $2, ... numbered from one.
//
// Values arrive as text and paramTypes is NULL, so the server infers each
// parameter's type from where it appears: `WHERE id = $1` against a bigint
// column parses $1 as a bigint. That is why a string[] is enough of a call
// shape despite the language having no heterogeneous array — the caller
// stringifies with str.fromLong and friends, and the server does the rest.
//
// SQL NULL is deliberately NOT expressible as a parameter. Whether a value is
// null is a structural decision the caller already knows — it changes the
// statement, not just its data — so the caller writes the NULL keyword into
// the SQL. An in-band sentinel string would collide with real data for no gain.
//
// Postgres only. SQLite and MySQL spell placeholders differently, and silently
// accepting a statement written for one dialect on another is how a query that
// looks bound stops being bound.
// ==========================================================================

#ifdef DEX_HAS_POSTGRES
// Borrows the argument array; the returned vector points into the DexStrings
// and must not outlive the call.
static const char** dex_db_param_vector(DexArrayString* args, int* count) {
    int n = args ? args->len : 0;
    *count = n;
    if (n == 0) return NULL;
    const char** values = (const char**)dex_xmalloc(sizeof(char*) * n);
    if (!values) { *count = 0; return NULL; }
    for (int i = 0; i < n; i++) {
        DexString* v = args->data[i];
        values[i] = v ? v->data : "";
    }
    return values;
}
#endif

int dex_db_query_params(int conn, const char* sql, DexArrayString* args) {
    if (conn < 0 || conn >= DEX_DB_MAX_CONNS) return -1;
    DexDbConn* c = dex_db_conn_at(conn);

#ifdef DEX_HAS_POSTGRES
    if (c->driver != DEX_DB_DRIVER_POSTGRES) {
        fprintf(stderr, "db.queryParams: bound parameters require the postgres driver\n");
        return -1;
    }

    int slot = dex_db_result_reserve();
    if (slot < 0) return -1;

    int nparams = 0;
    const char** values = dex_db_param_vector(args, &nparams);

    DexDbPool* pool = &c->pg_pool;
    int entry = dex_db_pool_acquire(pool);
    if (entry < 0) {
        free((void*)values);
        DEX_G_MAYBLOCK(pthread_mutex_lock(&dex_db_mutex));
        memset(&dex_db_results[slot], 0, sizeof(DexDbResult));
        pthread_mutex_unlock(&dex_db_mutex);
        return -1;
    }

    // Same two-attempt rule as dex_db_query: a connection can die between
    // checkout and use, but a statement Postgres rejects is not retried.
    PGresult* res = NULL;
    for (int attempt = 0; attempt < 2; attempt++) {
        res = dex_db_pg_exec_cached(pool, entry, sql, nparams, values);
        if (!res) {
            res = DEX_G_BLOCKING(PQexecParams(pool->connections[entry], sql, nparams,
                               NULL, values, NULL, NULL, 0));
        }
        dex_db_pg_note(res, PQresultStatus(res) == PGRES_TUPLES_OK);
        if (PQresultStatus(res) == PGRES_TUPLES_OK) break;
        int broken = dex_db_pg_broken(pool->connections[entry]);
        if (!broken && !dex_db_constraint_failed()) {
            fprintf(stderr, "db.queryParams error: %s", PQerrorMessage(pool->connections[entry]));
        }
        PQclear(res);
        res = NULL;
        if (!broken || attempt == 1) break;
        if (!dex_db_pg_revive(pool, entry)) break;
    }

    // A PGresult owns its rows outright, so the connection goes back now.
    dex_db_pool_release(pool, entry);
    free((void*)values);

    if (!res) {
        DEX_G_MAYBLOCK(pthread_mutex_lock(&dex_db_mutex));
        memset(&dex_db_results[slot], 0, sizeof(DexDbResult));
        pthread_mutex_unlock(&dex_db_mutex);
        return -1;
    }

    DEX_G_MAYBLOCK(pthread_mutex_lock(&dex_db_mutex));
    dex_db_results[slot].driver = DEX_DB_DRIVER_POSTGRES;
    dex_db_results[slot].pg_result = res;
    dex_db_results[slot].pg_row = -1;
    dex_db_results[slot].pg_nrows = PQntuples(res);
    dex_db_results[slot].pool_entry = -1;
    dex_db_results[slot].pool_conn = -1;
    pthread_mutex_unlock(&dex_db_mutex);
    return slot;
#else
    (void)sql; (void)args; (void)c;
    fprintf(stderr, "db.queryParams: this build has no postgres support\n");
    return -1;
#endif
}

int dex_db_exec_params(int conn, const char* sql, DexArrayString* args) {
    if (conn < 0 || conn >= DEX_DB_MAX_CONNS) return -1;
    DexDbConn* c = dex_db_conn_at(conn);

#ifdef DEX_HAS_POSTGRES
    if (c->driver != DEX_DB_DRIVER_POSTGRES) {
        fprintf(stderr, "db.execParams: bound parameters require the postgres driver\n");
        return -1;
    }

    int nparams = 0;
    const char** values = dex_db_param_vector(args, &nparams);

    DexDbPool* pool = &c->pg_pool;
    int entry = dex_db_pool_acquire(pool);
    if (entry < 0) { free((void*)values); return -1; }

    int n = -1;
    for (int attempt = 0; attempt < 2; attempt++) {
        PGresult* res = dex_db_pg_exec_cached(pool, entry, sql, nparams, values);
        if (!res) {
            res = DEX_G_BLOCKING(PQexecParams(pool->connections[entry], sql, nparams,
                               NULL, values, NULL, NULL, 0));
        }
        ExecStatusType status = PQresultStatus(res);
        dex_db_pg_note(res, status == PGRES_COMMAND_OK || status == PGRES_TUPLES_OK);
        if (status == PGRES_COMMAND_OK || status == PGRES_TUPLES_OK) {
            char* affected = PQcmdTuples(res);
            n = (affected && affected[0] != '\0') ? dex_parse_int(affected) : 0;
            PQclear(res);
            break;
        }
        int broken = dex_db_pg_broken(pool->connections[entry]);
        if (!broken && !dex_db_constraint_failed()) {
            fprintf(stderr, "db.execParams error: %s", PQerrorMessage(pool->connections[entry]));
        }
        PQclear(res);
        if (!broken || attempt == 1) break;
        if (!dex_db_pg_revive(pool, entry)) break;
    }

    dex_db_pool_release(pool, entry);
    free((void*)values);
    return n;
#else
    (void)sql; (void)args; (void)c;
    fprintf(stderr, "db.execParams: this build has no postgres support\n");
    return -1;
#endif
}

// ==========================================================================
// dex_db_notification
// ==========================================================================
// The connection is the listener's own (a LISTEN belongs to the session that
// ran it), so holding its entry while waiting keeps nobody else out. A
// connection the pool had to reopen listens to nothing until LISTEN runs again.
#ifdef DEX_HAS_POSTGRES
#include <time.h>

static long long dex_db_now_ms(void) {
    struct timespec ts;
    clock_gettime(CLOCK_MONOTONIC, &ts);
    return (long long)ts.tv_sec * 1000 + ts.tv_nsec / 1000000;
}

static void dex_db_sleep_ms(int ms) {
    if (ms <= 0) return;
    struct timespec ts = { ms / 1000, (long)(ms % 1000) * 1000000L };
    while (nanosleep(&ts, &ts) != 0 && errno == EINTR) {}
}
#endif

char* dex_db_notification(int conn, int timeout_ms) {
#ifdef DEX_HAS_POSTGRES
    if (conn >= 0 && conn < DEX_DB_MAX_CONNS && dex_db_conn_at(conn)->driver == DEX_DB_DRIVER_POSTGRES) {
        DexDbPool* pool = &dex_db_conn_at(conn)->pg_pool;
        int entry = dex_db_pool_acquire(pool);
        if (entry < 0) {
            // Unreachable: wait out the time rather than have a loop spin on it.
            dex_db_sleep_ms(timeout_ms);
            return dex_xstrdup("");
        }
        PGconn* pg = pool->connections[entry];
        char* out = NULL;
        long long deadline = dex_db_now_ms() + (timeout_ms > 0 ? timeout_ms : 0);
        for (;;) {
            if (!PQconsumeInput(pg)) break;
            PGnotify* n = PQnotifies(pg);
            if (n) {
                out = dex_xstrdup(n->extra ? n->extra : "");
                PQfreemem(n);
                break;
            }
            long long left = deadline - dex_db_now_ms();
            if (left <= 0) break;
            struct pollfd p = { PQsocket(pg), POLLIN, 0 };
            if (p.fd < 0) break;
            int r = poll(&p, 1, (int)left);
            if (r < 0 && errno != EINTR) break;
        }
        dex_db_pool_release(pool, entry);
        return out ? out : dex_xstrdup("");
    }
#else
    (void)conn;
    (void)timeout_ms;
#endif
    return dex_xstrdup("");
}
