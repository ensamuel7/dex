// --- Named zones ---
// A zone's offsets come from its TZif file (RFC 8536) in the zone database,
// read here rather than through localtime_r: the C library reads a named zone
// only through the process's TZ, and setting that races with every getenv on
// another thread.
#include <dirent.h>
#include <fcntl.h>
#include <limits.h>
#include <stdint.h>
#include <string.h>
#include <sys/stat.h>

#ifndef O_CLOEXEC
#define O_CLOEXEC 0
#endif

#define DEX_TZ_MAX_FILE (256 * 1024)
#define DEX_TZ_MAX_NAME 255

// A date in a POSIX TZ rule: Jn (1-365, never counting February 29), n
// (0-365, counting it) or Mm.w.d (weekday d of week w of month m, 5 = last).
typedef struct {
    char kind;
    int a, b, c;
    int32_t time;  // seconds after local midnight; RFC 8536 allows -167h to 167h
} DexTzDate;

typedef struct {
    int32_t std, dst;  // seconds east of UTC
    int has_dst;
    DexTzDate start, end;
} DexTzRule;

// Parsed once and never changed or freed after it is published in the cache,
// so a caller keeps using one after the lock is released.
typedef struct DexZone {
    struct DexZone* next;
    char* name;
    size_t name_len;
    int64_t* at;      // transition instants, ascending
    int32_t* off;     // the offset in effect from at[i]
    int n;
    int32_t before;   // the offset before the first transition: time type 0
    int has_rule;
    DexTzRule rule;   // the footer, for instants from the last transition on
} DexZone;

static pthread_mutex_t dex_tz_lock = PTHREAD_MUTEX_INITIALIZER;
static DexZone* dex_tz_zones = NULL;
static pthread_once_t dex_tz_dir_once = PTHREAD_ONCE_INIT;
static const char* dex_tz_dir_path = "/usr/share/zoneinfo";

static void dex_tz_dir_init(void) {
    const char* dir = getenv("TZDIR");
    if (dir && dir[0]) {
        dex_tz_dir_path = dex_xstrdup(dir);
    }
}

// Letters, digits, _ - + in /-separated parts, none empty. With no dot at all
// a name cannot say .., and with no leading / it cannot leave the directory.
static int dex_tz_name_ok(const char* s, size_t n) {
    if (n == 0 || n > DEX_TZ_MAX_NAME || s[0] == '/' || s[n - 1] == '/') return 0;

    for (size_t i = 0; i < n; i++) {
        char c = s[i];
        int ok = (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') ||
            c == '_' || c == '-' || c == '+' || (c == '/' && s[i + 1] != '/');
        if (!ok) return 0;
    }
    return 1;
}

static int64_t dex_tz_be(const unsigned char* p, int bytes) {
    uint64_t v = 0;
    for (int i = 0; i < bytes; i++) v = (v << 8) | p[i];
    if (bytes == 4) return (int32_t)(uint32_t)v;
    return (int64_t)v;
}

// Days since 1970-01-01 of a proleptic Gregorian date (Howard Hinnant's
// days_from_civil), and the year a day falls in.
static int64_t dex_tz_days(int64_t y, int m, int d) {
    y -= m <= 2;
    int64_t era = (y >= 0 ? y : y - 399) / 400;
    int64_t yoe = y - era * 400;
    int64_t doy = (153 * (m + (m > 2 ? -3 : 9)) + 2) / 5 + d - 1;
    int64_t doe = yoe * 365 + yoe / 4 - yoe / 100 + doy;
    return era * 146097 + doe - 719468;
}

static int64_t dex_tz_year(int64_t z) {
    z += 719468;
    int64_t era = (z >= 0 ? z : z - 146096) / 146097;
    int64_t doe = z - era * 146097;
    int64_t yoe = (doe - doe / 1460 + doe / 36524 - doe / 146096) / 365;
    int64_t doy = doe - (365 * yoe + yoe / 4 - yoe / 100);
    int64_t mp = (5 * doy + 2) / 153;
    return yoe + era * 400 + (mp >= 10);
}

static int64_t dex_tz_floor_div(int64_t a, int64_t b) {
    int64_t q = a / b;
    return (a % b != 0 && (a < 0) != (b < 0)) ? q - 1 : q;
}

static int dex_tz_leap(int64_t y) {
    return (y % 4 == 0 && y % 100 != 0) || y % 400 == 0;
}

// The day of the year, from 0, that a rule date names.
static int64_t dex_tz_rule_day(const DexTzDate* d, int64_t year) {
    static const int dim[12] = {31, 28, 31, 30, 31, 30, 31, 31, 30, 31, 30, 31};
    if (d->kind == 'J') return d->a - 1 + (dex_tz_leap(year) && d->a >= 60);
    if (d->kind == 'D') return d->a;

    int64_t jan1 = dex_tz_days(year, 1, 1);
    int64_t first = dex_tz_days(year, d->a, 1);
    int wday = (int)(((first % 7) + 11) % 7);  // 1970-01-01 was a Thursday
    int day = (d->c - wday + 7) % 7 + (d->b - 1) * 7;
    int len = dim[d->a - 1] + (d->a == 2 && dex_tz_leap(year));
    while (day >= len) day -= 7;
    return first - jan1 + day;
}

static int32_t dex_tz_rule_offset(const DexTzRule* r, int64_t t) {
    if (!r->has_dst) return r->std;

    int64_t year = dex_tz_year(dex_tz_floor_div(t + r->std, 86400));
    int64_t jan1 = dex_tz_days(year, 1, 1) * 86400;
    // A start is written in standard time and an end in daylight time.
    int64_t start = jan1 + dex_tz_rule_day(&r->start, year) * 86400 + r->start.time - r->std;
    int64_t end = jan1 + dex_tz_rule_day(&r->end, year) * 86400 + r->end.time - r->dst;
    int in_dst = start < end ? (t >= start && t < end) : !(t >= end && t < start);
    return in_dst ? r->dst : r->std;
}

static const char* dex_tz_num(const char* s, int* out, int max) {
    if (*s < '0' || *s > '9') return NULL;
    int v = 0;
    while (*s >= '0' && *s <= '9') {
        v = v * 10 + (*s++ - '0');
        if (v > max) return NULL;
    }
    *out = v;
    return s;
}

// [+-]hh[:mm[:ss]], hours up to 167 as RFC 8536 allows.
static const char* dex_tz_hms(const char* s, int32_t* out) {
    int sign = 1, h = 0, m = 0, sec = 0;
    if (*s == '+' || *s == '-') sign = *s++ == '-' ? -1 : 1;
    if (!(s = dex_tz_num(s, &h, 167))) return NULL;
    if (*s == ':' && !(s = dex_tz_num(s + 1, &m, 59))) return NULL;
    if (*s == ':' && !(s = dex_tz_num(s + 1, &sec, 59))) return NULL;
    *out = sign * (h * 3600 + m * 60 + sec);
    return s;
}

static const char* dex_tz_abbr(const char* s) {
    const char* from = s;
    if (*s == '<') {
        while (*s && *s != '>') s++;
        return *s == '>' && s - from > 1 ? s + 1 : NULL;
    }
    while ((*s >= 'a' && *s <= 'z') || (*s >= 'A' && *s <= 'Z')) s++;
    return s - from >= 3 ? s : NULL;
}

static const char* dex_tz_date(const char* s, DexTzDate* d) {
    d->time = 7200;
    if (*s == 'J') {
        d->kind = 'J';
        if (!(s = dex_tz_num(s + 1, &d->a, 365)) || d->a < 1) return NULL;
    } else if (*s == 'M') {
        d->kind = 'M';
        if (!(s = dex_tz_num(s + 1, &d->a, 12)) || d->a < 1 || *s != '.') return NULL;
        if (!(s = dex_tz_num(s + 1, &d->b, 5)) || d->b < 1 || *s != '.') return NULL;
        if (!(s = dex_tz_num(s + 1, &d->c, 6))) return NULL;
    } else {
        d->kind = 'D';
        if (!(s = dex_tz_num(s, &d->a, 365))) return NULL;
    }

    if (*s == '/') return dex_tz_hms(s + 1, &d->time);
    return s;
}

// A POSIX TZ string as a TZif footer writes it: std offset [dst [offset]
// [,start[/time],end[/time]]]. Its offsets count hours west, so they are
// negated here.
static int dex_tz_parse_rule(const char* s, DexTzRule* r) {
    int32_t west;
    memset(r, 0, sizeof *r);
    if (!(s = dex_tz_abbr(s)) || !(s = dex_tz_hms(s, &west))) return 0;
    r->std = -west;
    if (!*s) return 1;

    if (!(s = dex_tz_abbr(s))) return 0;
    r->has_dst = 1;
    r->dst = r->std + 3600;
    if (*s && *s != ',') {
        if (!(s = dex_tz_hms(s, &west))) return 0;
        r->dst = -west;
    }

    // No rule after a daylight name means the US one, as glibc and Go read it.
    const char* rule = *s ? s : ",M3.2.0,M11.1.0";
    if (*rule != ',' || !(rule = dex_tz_date(rule + 1, &r->start))) return 0;
    if (*rule != ',' || !(rule = dex_tz_date(rule + 1, &r->end))) return 0;
    return *rule == '\0';
}

// The bytes a data block of this header's counts takes, or 0 if they do not
// fit in what is left of the file. Only a block that is read needs a type: a
// slim file's 32-bit block may be empty.
static size_t dex_tz_block(const unsigned char* h, size_t left, int tsize, int read) {
    uint32_t isut = (uint32_t)dex_tz_be(h + 20, 4), isstd = (uint32_t)dex_tz_be(h + 24, 4);
    uint32_t leap = (uint32_t)dex_tz_be(h + 28, 4), timecnt = (uint32_t)dex_tz_be(h + 32, 4);
    uint32_t typecnt = (uint32_t)dex_tz_be(h + 36, 4), charcnt = (uint32_t)dex_tz_be(h + 40, 4);
    if (timecnt > DEX_TZ_MAX_FILE || (read && typecnt == 0) || typecnt > 256 || charcnt > DEX_TZ_MAX_FILE ||
        leap > DEX_TZ_MAX_FILE || isstd > typecnt || isut > typecnt) {
        return 0;
    }

    size_t need = (size_t)timecnt * (tsize + 1) + (size_t)typecnt * 6 + charcnt + (size_t)leap * (tsize + 4) +
        isstd + isut;
    return need <= left ? need : 0;
}

static int dex_tz_parse(const unsigned char* p, size_t len, DexZone* z) {
    if (len < 44 || memcmp(p, "TZif", 4) != 0) return 0;

    // A version 2 or later file repeats its data with 64-bit times after the
    // 32-bit block, then ends in the footer; only that second copy is read.
    int tsize = p[4] >= '2' ? 8 : 4;
    const unsigned char* h = p;
    size_t size = dex_tz_block(h, len - 44, 4, tsize == 4);
    if (!size && (tsize == 4 || dex_tz_be(h + 20, 4) | dex_tz_be(h + 24, 4) | dex_tz_be(h + 28, 4) |
                  dex_tz_be(h + 32, 4) | dex_tz_be(h + 36, 4) | dex_tz_be(h + 40, 4))) {
        return 0;
    }

    if (tsize == 8) {
        h = p + 44 + size;
        if ((size_t)(h - p) + 44 > len || memcmp(h, "TZif", 4) != 0) return 0;
        if (!(size = dex_tz_block(h, len - (size_t)(h - p) - 44, 8, 1))) return 0;
    }

    uint32_t timecnt = (uint32_t)dex_tz_be(h + 32, 4), typecnt = (uint32_t)dex_tz_be(h + 36, 4);
    const unsigned char* times = h + 44;
    const unsigned char* idx = times + (size_t)timecnt * tsize;
    const unsigned char* types = idx + timecnt;
    int32_t offsets[256];
    for (uint32_t i = 0; i < typecnt; i++) {
        int64_t off = dex_tz_be(types + i * 6, 4);
        if (off < -89999 || off > 93599) return 0;  // RFC 8536's bounds
        offsets[i] = (int32_t)off;
    }

    z->n = (int)timecnt;
    z->before = offsets[0];
    z->at = dex_xmallocarray(timecnt ? timecnt : 1, sizeof(int64_t));
    z->off = dex_xmallocarray(timecnt ? timecnt : 1, sizeof(int32_t));
    for (uint32_t i = 0; i < timecnt; i++) {
        z->at[i] = dex_tz_be(times + (size_t)i * tsize, tsize);
        if (idx[i] >= typecnt || (i > 0 && z->at[i] <= z->at[i - 1])) return 0;
        z->off[i] = offsets[idx[i]];
    }

    if (tsize == 8) {
        // An unreadable footer leaves the last transition's offset in force.
        const char* foot = (const char*)(h + 44 + size);
        const char* end = (const char*)p + len;
        if (foot < end && *foot == '\n') {
            const char* nl = memchr(foot + 1, '\n', (size_t)(end - foot - 1));
            if (nl && nl - foot - 1 < 256) {
                char rule[256];
                memcpy(rule, foot + 1, (size_t)(nl - foot - 1));
                rule[nl - foot - 1] = '\0';
                z->has_rule = rule[0] && dex_tz_parse_rule(rule, &z->rule);
            }
        }
    }
    return 1;
}

static void dex_tz_free(DexZone* z) {
    free(z->at);
    free(z->off);
    free(z->name);
    free(z);
}

// Whether each part of the name is spelled as its directory spells it. On a
// case-insensitive file system, macOS's by default, "europe/london" opens
// Europe/London, and a name has to mean the same on a Linux server.
static int dex_tz_spelled(const char* name, size_t n) {
    char dir[PATH_MAX];
    size_t at = 0;
    int w = snprintf(dir, sizeof dir, "%s", dex_tz_dir_path);
    if (w < 0 || (size_t)w >= sizeof dir) return 0;

    while (at < n) {
        const char* slash = memchr(name + at, '/', n - at);
        size_t len = (slash ? (size_t)(slash - name) : n) - at;
        DIR* d = opendir(dir);
        if (!d) return 0;

        int found = 0;
        struct dirent* e;
        while (!found && (e = readdir(d))) {
            found = strlen(e->d_name) == len && memcmp(e->d_name, name + at, len) == 0;
        }
        closedir(d);
        if (!found) return 0;

        size_t used = strlen(dir);
        if (used + 1 + len >= sizeof dir) return 0;
        dir[used] = '/';
        memcpy(dir + used + 1, name + at, len);
        dir[used + 1 + len] = '\0';
        at += len + 1;
    }
    return 1;
}

static DexZone* dex_tz_load(const char* name, size_t n) {
    pthread_once(&dex_tz_dir_once, dex_tz_dir_init);
    char path[PATH_MAX];
    int w = snprintf(path, sizeof path, "%s/%.*s", dex_tz_dir_path, (int)n, name);
    if (w < 0 || (size_t)w >= sizeof path) return NULL;

    int fd = open(path, O_RDONLY | O_CLOEXEC);
    if (fd < 0) return NULL;

    struct stat st;
    if (fstat(fd, &st) != 0 || !S_ISREG(st.st_mode) || st.st_size < 44 || st.st_size > DEX_TZ_MAX_FILE) {
        close(fd);
        return NULL;
    }

    size_t len = (size_t)st.st_size, got = 0;
    unsigned char* buf = dex_xmalloc(len);
    while (got < len) {
        ssize_t r = read(fd, buf + got, len - got);
        if (r < 0 && errno == EINTR) continue;
        if (r <= 0) break;
        got += (size_t)r;
    }
    close(fd);

    DexZone* z = dex_xcalloc(1, sizeof(DexZone));
    if (got != len || !dex_tz_parse(buf, len, z) || !dex_tz_spelled(name, n)) {
        free(buf);
        dex_tz_free(z);
        return NULL;
    }

    free(buf);
    z->name = dex_xmalloc(n + 1);
    memcpy(z->name, name, n);
    z->name[n] = '\0';
    z->name_len = n;
    return z;
}

static const DexZone* dex_tz_cached(const char* name, size_t n) {
    for (DexZone* z = dex_tz_zones; z; z = z->next) {
        if (z->name_len == n && memcmp(z->name, name, n) == 0) return z;
    }
    return NULL;
}

// A name the database has no readable file for is not cached, so the cache
// holds at most one entry per file in the zone directory.
static const DexZone* dex_tz_find(const char* name, size_t n) {
    if (!dex_tz_name_ok(name, n)) return NULL;

    pthread_mutex_lock(&dex_tz_lock);
    const DexZone* hit = dex_tz_cached(name, n);
    pthread_mutex_unlock(&dex_tz_lock);
    if (hit) return hit;

    DexZone* z = dex_tz_load(name, n);
    if (!z) return NULL;

    pthread_mutex_lock(&dex_tz_lock);
    hit = dex_tz_cached(name, n);
    if (!hit) {
        z->next = dex_tz_zones;
        dex_tz_zones = z;
        hit = z;
        z = NULL;
    }
    pthread_mutex_unlock(&dex_tz_lock);
    if (z) dex_tz_free(z);
    return hit;
}

static int dex_tz_is_utc(DexString* zone) {
    return zone->len == 3 && memcmp(zone->data, "UTC", 3) == 0;
}

_Bool dex_time_is_zone(DexString* zone) {
    return dex_tz_is_utc(zone) || dex_tz_find(zone->data, zone->len) != NULL;
}

long dex_time_offset(DexString* zone, long at) {
    if (dex_tz_is_utc(zone)) return 0;

    const DexZone* z = dex_tz_find(zone->data, zone->len);
    if (!z) {
        if (dex_tz_name_ok(zone->data, zone->len)) {
            fprintf(stderr, "runtime error: time.offset: unknown time zone \"%s\"\n", zone->data);
        } else {
            fprintf(stderr, "runtime error: time.offset: not a time zone name\n");
        }
        exit(1);
    }

    int64_t t = (int64_t)at;
    if (z->n == 0 || t >= z->at[z->n - 1]) {
        if (z->has_rule) return dex_tz_rule_offset(&z->rule, t);
        return z->n == 0 ? z->before : z->off[z->n - 1];
    }

    if (t < z->at[0]) return z->before;

    int lo = 0, hi = z->n - 1;
    while (lo < hi) {
        int mid = lo + (hi - lo + 1) / 2;
        if (z->at[mid] <= t) {
            lo = mid;
        } else {
            hi = mid - 1;
        }
    }
    return z->off[lo];
}
