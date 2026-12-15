/* threadpool.c — Worker thread pools for spawn and the servers
 *
 * Provides:
 *   - DexThreadPool: worker thread pool with condvar work queue. Fixed-size
 *     (dex_pool_create, http.threads(n)) or elastic (dex_pool_create_elastic:
 *     spawn, and the http and ws handler pools by default). An elastic pool
 *     grows a thread whenever no worker is idle up to `eager` threads, and
 *     past that only while its threads are blocked (see dex_pool_monitor), so
 *     a task starts even if every earlier one never returns; extra threads
 *     exit after DEX_POOL_IDLE_EXIT_SEC idle
 *   - Global spawn pool: lazily initialized, used by all spawn expressions
 *
 * All symbols are static to avoid collisions when linked into a single translation unit.
 */

#include <stdlib.h>
#include <string.h>
#include <pthread.h>
#include <unistd.h>
#include <stdio.h>
#include <time.h>
#include <sys/time.h>

/* Elastic pools: hard ceiling on threads, and how long a thread above the base
 * size waits for work before exiting. 256 spawns finished 10,000 outbound
 * requests in waves, 4.7x slower than one thread each (Linux, 2026-12-15); a
 * thread's stack is only reserved until it is touched. */
#ifndef DEX_SPAWN_MAX_THREADS
#define DEX_SPAWN_MAX_THREADS 4096
#endif
#define DEX_SPAWN_EAGER_THREADS 256
#define DEX_POOL_IDLE_EXIT_SEC 60
/* About 20-50 microseconds of polling before an idle worker sleeps. */
#define DEX_POOL_SPIN 2000
/* How often the monitor looks at a pool with work waiting, and how many
 * threads it starts before letting submitters at the lock again. */
#define DEX_POOL_TICK_US 1000
#define DEX_POOL_GROW_BATCH 64
#define DEX_POOL_SPARE 1024

static inline void dex_cpu_relax(void) {
#if defined(__x86_64__) || defined(__i386__)
    __builtin_ia32_pause();
#elif defined(__aarch64__)
    __asm__ __volatile__("yield");
#endif
}

/* ── Worker thread pool ──────────────────────────────────────────── */

typedef struct DexWorkItem {
    void (*func)(void*);
    void* arg;
    struct DexWorkItem* next;
} DexWorkItem;

typedef struct {
    pthread_t*      threads;
    int             num_threads;
    pthread_mutex_t mutex;
    pthread_cond_t  cond;
    DexWorkItem*    head;
    DexWorkItem*    tail;
    int             shutdown;
    /* Elastic pools only; everything below is guarded by mutex. */
    int             elastic;
    int             base_threads; /* slots [0, base) never idle-exit */
    int             eager;        /* grow on submit up to this many */
    int             max_threads;  /* capacity of threads/slot_state */
    double          cpu_share;    /* cores this process may use */
    int             monitoring;   /* monitor thread started */
    pthread_t       monitor;
    pthread_cond_t  monitor_cond;
    int             live;         /* threads started and not exited */
    int             idle;         /* threads waiting for work */
    int             starting;     /* threads started, not yet looking for work */
    unsigned long   taken;        /* items workers have taken, ever */
    int             spinning;     /* idle workers polling for work, not parked */
    int             spin_limit;   /* most that may poll at once */
    int             parked;       /* idle workers asleep on cond */
    int             waking;       /* signalled, not yet back from the wait */
    int             chain;        /* wake one seeker at a time (see dex_pool_wake_locked) */
    DexWorkItem*    spare;        /* finished items for submit to reuse */
    int             spare_len;
    int             pending;      /* items queued, not yet taken */
    int             warned;       /* cap warning printed */
    const char*     busy;         /* what the cap warning says is running */
    unsigned char*  slot_state;   /* 0 empty, 1 running, 2 exited (join me) */
} DexThreadPool;

static void* dex_pool_worker(void* arg) {
    DexThreadPool* pool = (DexThreadPool*)arg;
    char alt[DEX_ALTSTACK_SIZE];
    size_t stack = 0;
    pthread_attr_t attr;
    pthread_attr_init(&attr);
    pthread_attr_getstacksize(&attr, &stack);
    pthread_attr_destroy(&attr);
    dex_guard_thread((char*)&stack, stack, alt);
    for (;;) {
        pthread_mutex_lock(&pool->mutex);
        while (!pool->head && !pool->shutdown) {
            pthread_cond_wait(&pool->cond, &pool->mutex);
        }
        if (pool->shutdown && !pool->head) {
            pthread_mutex_unlock(&pool->mutex);
            break;
        }
        DexWorkItem* item = pool->head;
        pool->head = item->next;
        if (!pool->head) pool->tail = NULL;
        pthread_mutex_unlock(&pool->mutex);

        item->func(item->arg);
        free(item);
    }
    return NULL;
}

static int dex_pool_default_threads(int num_threads) {
    if (num_threads <= 0) {
#ifdef _SC_NPROCESSORS_ONLN
        long ncpu = sysconf(_SC_NPROCESSORS_ONLN);
        num_threads = (int)(ncpu > 0 ? ncpu : 4);
#else
        num_threads = 4;
#endif
        if (num_threads > 16) num_threads = 16;
        if (num_threads < 4) num_threads = 4;
    }
    return num_threads;
}

static DexThreadPool* dex_pool_create(int num_threads) {
    num_threads = dex_pool_default_threads(num_threads);

    DexThreadPool* pool = (DexThreadPool*)dex_xcalloc(1, sizeof(DexThreadPool));
    pool->num_threads = num_threads;
    pool->threads = (pthread_t*)dex_xcalloc(num_threads, sizeof(pthread_t));
    pthread_mutex_init(&pool->mutex, NULL);
    pthread_cond_init(&pool->cond, NULL);
    pool->head = NULL;
    pool->tail = NULL;
    pool->shutdown = 0;

    for (int i = 0; i < num_threads; i++) {
        pthread_create(&pool->threads[i], NULL, dex_pool_worker, pool);
    }
    return pool;
}

/* ── Elastic pool ────────────────────────────────────────────────── */

typedef struct {
    DexThreadPool* pool;
    int            slot;
} DexElasticArg;

/* Wake a parked worker for queued work, unless enough are already polling or
 * on their way: at most spin_limit look for work at once, and each that finds
 * some wakes the next while work remains (as Go's scheduler does). A burst of
 * 64 tiny spawns woke a thread each, 4.3 us a spawn against Go's 0.8; most of
 * it was the kernel's wake-ups. Caller holds pool->mutex. */
static void dex_pool_wake_locked(DexThreadPool* pool) {
    int seeking = pool->spinning + pool->waking;
    if (pool->pending > seeking && seeking < pool->spin_limit && pool->parked > pool->waking) {
        pool->waking++;
        pthread_cond_signal(&pool->cond);
    }
}

static void* dex_pool_elastic_worker(void* arg) {
    DexElasticArg a = *(DexElasticArg*)arg;
    free(arg);
    DexThreadPool* pool = a.pool;
    char alt[DEX_ALTSTACK_SIZE];
    size_t stack = 0;
    pthread_attr_t attr;
    pthread_attr_init(&attr);
    pthread_attr_getstacksize(&attr, &stack);
    pthread_attr_destroy(&attr);
    dex_guard_thread((char*)&stack, stack, alt);
    int extra = a.slot >= pool->base_threads;
    pthread_mutex_lock(&pool->mutex);
    pool->starting--;
    for (;;) {
        int timed_out = 0;
        int sought = 0;
        pool->idle++;
        /* Work tends to arrive in bursts (a request's relations, spawned a
         * microsecond apart), so look for the next item briefly before parking:
         * a parked worker costs the submitter a futex wake and a context switch.
         * Only a few poll at once: with thousands of threads finishing together,
         * all of them polling was 9% of a server's time, and each found nothing
         * the first one would not have. The count changes only under the mutex,
         * and drops before the queue is looked at again, which is what lets a
         * submitter skip the wake when a poller will take its item. */
        if (!pool->head && !pool->shutdown && pool->spinning < pool->spin_limit) {
            sought = 1;
            pool->spinning++;
            pthread_mutex_unlock(&pool->mutex);
            for (int spin = 0; spin < DEX_POOL_SPIN && !__atomic_load_n(&pool->head, __ATOMIC_RELAXED); spin++) {
                dex_cpu_relax();
            }
            pthread_mutex_lock(&pool->mutex);
            pool->spinning--;
        }
        while (!pool->head && !pool->shutdown && !timed_out) {
            sought = 1;
            pool->parked++;
            if (extra) {
                struct timeval now;
                struct timespec until;
                gettimeofday(&now, NULL);
                until.tv_sec = now.tv_sec + DEX_POOL_IDLE_EXIT_SEC;
                until.tv_nsec = (long)now.tv_usec * 1000;
                if (pthread_cond_timedwait(&pool->cond, &pool->mutex, &until) != 0 && !pool->head)
                    timed_out = 1;
            } else {
                pthread_cond_wait(&pool->cond, &pool->mutex);
            }
            pool->parked--;
            /* Which wait a signal ended is not known; counting any return
             * against it can only undercount, which costs a wake, never one
             * that is owed. */
            if (pool->waking > 0) pool->waking--;
        }
        pool->idle--;
        if (!pool->head) {
            /* Shutdown with an empty queue: the destroyer joins this slot.
             * Idle timeout: mark the slot for the next grow (or the destroyer)
             * to join. Either way, touch nothing of pool after unlocking. */
            pool->live--;
            if (!pool->shutdown) pool->slot_state[a.slot] = 2;
            pthread_mutex_unlock(&pool->mutex);
            break;
        }
        DexWorkItem* item = pool->head;
        /* Atomic because pollers read head without the mutex. */
        __atomic_store_n(&pool->head, item->next, __ATOMIC_RELAXED);
        if (!pool->head) pool->tail = NULL;
        pool->pending--;
        pool->taken++;
        /* A worker that went looking and found work passes the search on. */
        if (sought && pool->chain) dex_pool_wake_locked(pool);
        pthread_mutex_unlock(&pool->mutex);

        item->func(item->arg);

        pthread_mutex_lock(&pool->mutex);
        /* Kept for the next submit rather than freed: an item made on the
         * submitting thread and freed on this one took glibc's slow path
         * between threads, and its arena lock, on every spawn. */
        if (pool->spare_len < DEX_POOL_SPARE) {
            item->next = pool->spare;
            pool->spare = item;
            pool->spare_len++;
        } else {
            free(item);
        }
    }
    return NULL;
}

/* Start one more worker; 0 when none could start. Caller holds pool->mutex. At
 * the cap, or if the OS refuses a thread, the item waits in the queue as on a
 * fixed pool. */
static int dex_pool_grow_locked(DexThreadPool* pool) {
    int slot = -1;
    if (pool->live < pool->max_threads) {
        for (int i = 0; i < pool->max_threads; i++) {
            if (pool->slot_state[i] == 2) {
                /* Exited after an idle timeout; it no longer needs the mutex. */
                pthread_join(pool->threads[i], NULL);
                pool->slot_state[i] = 0;
            }
            if (pool->slot_state[i] == 0) { slot = i; break; }
        }
    }
    if (slot >= 0) {
        DexElasticArg* a = (DexElasticArg*)dex_xmalloc(sizeof(DexElasticArg));
        a->pool = pool;
        a->slot = slot;
        if (pthread_create(&pool->threads[slot], NULL, dex_pool_elastic_worker, a) == 0) {
            pool->slot_state[slot] = 1;
            pool->live++;
            pool->starting++;
            return 1;
        }
        free(a);
    }
    if (!pool->warned) {
        pool->warned = 1;
        if (pool->live >= pool->max_threads)
            fprintf(stderr, "dex: %d %s at once (the limit); "
                            "the rest wait until one finishes\n", pool->live, pool->busy);
        else
            fprintf(stderr, "dex: could not start another thread (%d %s); "
                            "the rest wait until one finishes\n", pool->live, pool->busy);
    }
    return 0;
}

/* The cores this process may use: the online count, or fewer under a cgroup
 * CPU limit (a Kubernetes pod's), which the online count does not show. */
static double dex_pool_cpus(void) {
    long n = sysconf(_SC_NPROCESSORS_ONLN);
    double cpus = n > 0 ? (double)n : 1.0;
#ifdef __linux__
    FILE* f = fopen("/sys/fs/cgroup/cpu.max", "r");
    if (f) {
        char quota[32];
        long period = 0;
        if (fscanf(f, "%31s %ld", quota, &period) == 2 && strcmp(quota, "max") != 0 && period > 0) {
            double limit = (double)atol(quota) / (double)period;
            if (limit > 0 && limit < cpus) cpus = limit;
        }
        fclose(f);
    }
#endif
    return cpus;
}

static double dex_pool_seconds(clockid_t clock) {
    struct timespec t;
    clock_gettime(clock, &t);
    return (double)t.tv_sec + (double)t.tv_nsec / 1e9;
}

/* Past `eager` threads, a busy pool is not by itself a reason to grow: tiny
 * spawns or quick handlers keep every thread busy because the cores are, and
 * more threads only add their start-up and context switches (10,000 tiny
 * spawns took 266 ms growing on every submit, 78 ms with 256 threads). So
 * while work waits, this looks once a tick at how much CPU the process used:
 * well under its share means the threads are blocked (on a socket, a sleep, a
 * child process, a loop that never returns) and the waiting work gets threads
 * of its own; near its share, it waits for one to come free. Both have to
 * say blocked, and the queue must not have moved past what waited a tick ago:
 * four server processes on four cores each read under their share (the
 * kernel's network time is no one's), and instant handlers grew 20-60 threads
 * a process and lost a quarter of their throughput. */
/* Whether queued work may be stuck behind blocked workers: more than the idle
 * ones can take, or, in a chained pool, more than the ones looking for work
 * while others are parked. Caller holds pool->mutex. */
static int dex_pool_backlog_locked(DexThreadPool* pool) {
    if (pool->pending > pool->idle + pool->starting && pool->live < pool->max_threads) return 1;
    return pool->chain && pool->pending > pool->spinning + pool->waking && pool->parked > pool->waking;
}

static void* dex_pool_monitor(void* arg) {
    DexThreadPool* pool = (DexThreadPool*)arg;
    pthread_mutex_lock(&pool->mutex);
    while (!pool->shutdown) {
        if (!dex_pool_backlog_locked(pool)) {
            pthread_cond_wait(&pool->monitor_cond, &pool->mutex);
            continue;
        }
        unsigned long taken = pool->taken;
        int queued = pool->pending;
        double cpu = dex_pool_seconds(CLOCK_PROCESS_CPUTIME_ID);
        double wall = dex_pool_seconds(CLOCK_MONOTONIC);
        pthread_mutex_unlock(&pool->mutex);
        usleep(DEX_POOL_TICK_US);
        double used = (dex_pool_seconds(CLOCK_PROCESS_CPUTIME_ID) - cpu) /
                      (dex_pool_seconds(CLOCK_MONOTONIC) - wall);
        pthread_mutex_lock(&pool->mutex);
        /* Everything queued a tick ago has been taken: the threads keep up. */
        if (pool->taken - taken >= (unsigned long)queued) continue;
        if (used >= pool->cpu_share * 0.75) continue;
#ifdef DEX_HAS_CHANNELS
        if (__atomic_load_n(&dex_chan_full_waiters, __ATOMIC_RELAXED) * 2 >= pool->live - pool->idle - pool->starting) continue;
#endif
        /* Blocked work: wake every parked worker it needs at once rather than
         * one after another. */
        for (int n = pool->pending - pool->spinning - pool->waking; n > 0 && pool->parked > pool->waking; n--) {
            pool->waking++;
            pthread_cond_signal(&pool->cond);
        }
        int want = pool->pending - pool->idle - pool->starting;
        for (int i = 0; i < want && !pool->shutdown; i++) {
            if (!dex_pool_grow_locked(pool)) break;
            if ((i + 1) % DEX_POOL_GROW_BATCH == 0) {
                pthread_mutex_unlock(&pool->mutex);
                pthread_mutex_lock(&pool->mutex);
            }
        }
    }
    pthread_mutex_unlock(&pool->mutex);
    return NULL;
}

/* eager 0 means the base size: grow on submit only to the CPU count. */
static DexThreadPool* dex_pool_create_elastic(int base_threads, int eager, int max_threads, const char* busy) {
    base_threads = dex_pool_default_threads(base_threads);
    if (max_threads < base_threads) max_threads = base_threads;
    if (eager < base_threads) eager = base_threads;
    if (eager > max_threads) eager = max_threads;

    DexThreadPool* pool = (DexThreadPool*)dex_xcalloc(1, sizeof(DexThreadPool));
    pool->elastic = 1;
    pool->busy = busy;
    pool->base_threads = base_threads;
    pool->eager = eager;
    pool->max_threads = max_threads;
    pool->cpu_share = dex_pool_cpus();
    pool->spin_limit = (int)(pool->cpu_share / 2);
    if (pool->spin_limit < 1) pool->spin_limit = 1;
    pool->num_threads = max_threads;
    pool->threads = (pthread_t*)dex_xcalloc(max_threads, sizeof(pthread_t));
    pool->slot_state = (unsigned char*)dex_xcalloc(max_threads, 1);
    pthread_mutex_init(&pool->mutex, NULL);
    pthread_cond_init(&pool->cond, NULL);
    pthread_cond_init(&pool->monitor_cond, NULL);

    pthread_mutex_lock(&pool->mutex);
    for (int i = 0; i < base_threads; i++) dex_pool_grow_locked(pool);
    pthread_mutex_unlock(&pool->mutex);
    return pool;
}

/* Have the monitor look at the queue; 0 when it could not be started. */
static int dex_pool_watch_locked(DexThreadPool* pool) {
    if (pool->monitoring) {
        pthread_cond_signal(&pool->monitor_cond);
    } else if (pthread_create(&pool->monitor, NULL, dex_pool_monitor, pool) == 0) {
        pool->monitoring = 1;
    } else {
        return 0;
    }
    return 1;
}

/* Work is waiting and every worker is busy. Caller holds pool->mutex. */
static void dex_pool_short_locked(DexThreadPool* pool) {
    if (pool->live < pool->eager || pool->live >= pool->max_threads || !dex_pool_watch_locked(pool)) {
        dex_pool_grow_locked(pool);
    }
}

static void dex_pool_submit(DexThreadPool* pool, void (*func)(void*), void* arg) {
    pthread_mutex_lock(&pool->mutex);
    DexWorkItem* item = pool->spare;
    if (item) {
        pool->spare = item->next;
        pool->spare_len--;
    } else {
        item = (DexWorkItem*)dex_xmalloc(sizeof(DexWorkItem));
    }
    item->func = func;
    item->arg = arg;
    item->next = NULL;
    if (pool->tail) {
        pool->tail->next = item;
    } else {
        __atomic_store_n(&pool->head, item, __ATOMIC_RELAXED);
    }
    pool->tail = item;
    if (pool->elastic) {
        pool->pending++;
        /* Every idle worker already has a queued item to take. */
        if (pool->pending > pool->idle + pool->starting) dex_pool_short_locked(pool);
        if (pool->chain) {
            dex_pool_wake_locked(pool);
            if (dex_pool_backlog_locked(pool)) dex_pool_watch_locked(pool);
        } else if (pool->pending > pool->spinning) {
            /* Every queued item has a poller to take it: no one needs waking. */
            pthread_cond_signal(&pool->cond);
        }
    } else {
        pthread_cond_signal(&pool->cond);
    }
    pthread_mutex_unlock(&pool->mutex);
}

static void dex_pool_destroy(DexThreadPool* pool) {
    if (!pool) return;
    pthread_mutex_lock(&pool->mutex);
    pool->shutdown = 1;
    pthread_cond_broadcast(&pool->cond);
    if (pool->elastic) pthread_cond_signal(&pool->monitor_cond);
    int monitoring = pool->monitoring;
    pthread_mutex_unlock(&pool->mutex);

    if (monitoring) pthread_join(pool->monitor, NULL);
    if (pool->elastic) {
        /* Workers drain the queue before exiting, and a task still running
         * may spawn (and so start a thread) meanwhile: claim and join slots
         * until none is left. A running task's own slot is never empty. */
        for (;;) {
            pthread_t t;
            int found = 0;
            pthread_mutex_lock(&pool->mutex);
            for (int i = 0; i < pool->max_threads; i++) {
                if (pool->slot_state[i]) {
                    t = pool->threads[i];
                    pool->slot_state[i] = 0;
                    found = 1;
                    break;
                }
            }
            pthread_mutex_unlock(&pool->mutex);
            if (!found) break;
            pthread_join(t, NULL);
        }
    } else {
        for (int i = 0; i < pool->num_threads; i++) {
            pthread_join(pool->threads[i], NULL);
        }
    }
    /* Free remaining items */
    DexWorkItem* item = pool->head;
    while (item) {
        DexWorkItem* next = item->next;
        free(item);
        item = next;
    }
    for (item = pool->spare; item;) {
        DexWorkItem* next = item->next;
        free(item);
        item = next;
    }
    pthread_mutex_destroy(&pool->mutex);
    pthread_cond_destroy(&pool->cond);
    if (pool->elastic) pthread_cond_destroy(&pool->monitor_cond);
    free(pool->threads);
    free(pool->slot_state);
    free(pool);
}

/* ── Global spawn pool ───────────────────────────────────────────── */

static DexThreadPool* _dex_spawn_pool = NULL;
static pthread_once_t _dex_spawn_pool_once = PTHREAD_ONCE_INIT;

static void dex_spawn_pool_create(void) {
    /* Base size from the CPU count as before; grows so a spawn never waits
     * behind tasks that never return (servers, forever loops). */
    _dex_spawn_pool = dex_pool_create_elastic(0, DEX_SPAWN_EAGER_THREADS, DEX_SPAWN_MAX_THREADS, "spawned tasks are running");
    _dex_spawn_pool->chain = 1;
}

static void dex_spawn_pool_init(void) {
    pthread_once(&_dex_spawn_pool_once, dex_spawn_pool_create);
}

#ifdef DEX_GREEN
static void dex_g_spawn(void (*fn)(void*), void* arg);
static void dex_g_wait_others(void);
#endif

static void dex_spawn_pool_shutdown(void) {
#ifdef DEX_GREEN
    dex_g_wait_others();
    return;
#endif
    if (_dex_spawn_pool) {
        dex_pool_destroy(_dex_spawn_pool);
        _dex_spawn_pool = NULL;
    }
}

static void dex_spawn_submit(void (*func)(void*), void* arg) {
#ifdef DEX_GREEN
    dex_g_spawn(func, arg);
    return;
#endif
    dex_spawn_pool_init();
    dex_pool_submit(_dex_spawn_pool, func, arg);
}
