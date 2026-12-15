/* green.c — green threads (DEX_GREEN=1 at build time; a prototype)
 *
 * Spawned tasks, and main, run on small stacks of their own, switched between
 * by hand-written assembly instead of the kernel. One scheduler thread per core
 * (a worker) runs them from its own run queue, then the global one, then by
 * stealing from another worker's; a task readied by a running one goes into
 * that worker's next slot, so a send hands the receiver the core at once. A
 * channel operation or a sleep that has to wait parks the task: it goes on the
 * channel's (or the timer's) wait list and its worker picks up the next one.
 *
 * Prototype limits, each a later phase: a blocking C call (curl, a database,
 * a file) holds its worker; a Dex mutex holds the worker while it waits; stacks
 * are 64 KB, with a guard page under the first DEX_G_GUARDED only (each costs
 * an mprotect and a mapping; 100,000 of them doubled the time to start
 * 100,000 tasks, and the process may hold 65,530 mappings); and a TLS address the C compiler kept across a
 * park would name the old worker's (fine for initial-exec TLS on x86-64 Linux,
 * where every access goes through %fs).
 */

#include <pthread.h>
#include <stdint.h>
#include <stdio.h>
#include <stdlib.h>
#include <string.h>
#include <time.h>
#include <unistd.h>
#include <sys/mman.h>

#ifndef DEX_GREEN_STACK
#define DEX_GREEN_STACK (64 * 1024)
#endif
#define DEX_G_SLAB (64u * 1024 * 1024)
#define DEX_G_LOCAL 256
#define DEX_G_SPIN 200
#define DEX_G_CACHE 64
#define DEX_G_GUARDED 4096
#define DEX_G_GRAB 32

typedef struct DexGTask {
    void*  sp;
    char*  stack;                 /* lowest address; the task itself sits at the top */
    void (*fn)(void*);
    void*  arg;
    struct DexGTask* next;        /* run queue or wait list, never both */
    /* Per-thread runtime stacks this task held when it parked. */
#ifdef DEX_DEFER_MAX
    size_t defer_n;
    DexClosure** defer;
#endif
#ifdef DEX_MAX_EXCEPTION_DEPTH
    int exc_top;
    DexExceptionFrame* exc;
    size_t cleanup_n;
    void** cleanup;
#endif
} DexGTask;

enum { DEX_G_AFTER_NONE, DEX_G_AFTER_UNLOCK, DEX_G_AFTER_DONE };

typedef struct DexGWorker {
    pthread_t       thread;
    void*           sched_sp;     /* the scheduler loop's context */
    DexGTask*       current;
    DexGTask*       runnext;
    /* Go's run queue: only the owner adds, at qtail; anyone takes from qhead
     * with a compare-and-swap, so neither side locks. */
    DexGTask*       q[DEX_G_LOCAL];
    uint32_t        qhead, qtail;
    char*           cache;        /* finished stacks for this worker's next spawns */
    int             cache_len;
    int             after;        /* what the scheduler does once a task has left */
    pthread_mutex_t* after_mutex;
    unsigned        rand;
} DexGWorker;

static DexGWorker*     dex_g_workers;
static int             dex_g_nworkers;
static __thread DexGWorker* dex_g_self_tls;

static pthread_mutex_t dex_g_global_mu = PTHREAD_MUTEX_INITIALIZER;
static DexGTask*       dex_g_global_head;
static DexGTask*       dex_g_global_tail;

static pthread_mutex_t dex_g_idle_mu = PTHREAD_MUTEX_INITIALIZER;
static pthread_cond_t  dex_g_idle_cond = PTHREAD_COND_INITIALIZER;
static int             dex_g_idle;      /* workers asleep */
static int             dex_g_spinning;  /* workers looking for work */
static long            dex_g_live;      /* tasks started and not finished */

/* ── Context switch ─────────────────────────────────────────────── */

#if defined(__APPLE__)
#define DEX_G_SYM(x) "_" #x
#else
#define DEX_G_SYM(x) #x
#endif

void dex_g_switch(void** save_sp, void* new_sp);
void dex_g_trampoline(void);
__attribute__((used, noinline)) void dex_g_task_main(void);

#if defined(__x86_64__)
__asm__(
    ".text\n"
    ".globl " DEX_G_SYM(dex_g_switch) "\n"
    DEX_G_SYM(dex_g_switch) ":\n"
    "    pushq %rbp\n    pushq %rbx\n    pushq %r12\n    pushq %r13\n    pushq %r14\n    pushq %r15\n"
    "    subq $8, %rsp\n    stmxcsr (%rsp)\n    fnstcw 4(%rsp)\n"
    "    movq %rsp, (%rdi)\n"
    "    movq %rsi, %rsp\n"
    "    ldmxcsr (%rsp)\n    fldcw 4(%rsp)\n    addq $8, %rsp\n"
    "    popq %r15\n    popq %r14\n    popq %r13\n    popq %r12\n    popq %rbx\n    popq %rbp\n"
    "    ret\n"
    ".globl " DEX_G_SYM(dex_g_trampoline) "\n"
    DEX_G_SYM(dex_g_trampoline) ":\n"
    "    call " DEX_G_SYM(dex_g_task_main) "\n"
    "    ud2\n");

static void* dex_g_initial_sp(char* stack, size_t size) {
    uintptr_t top = ((uintptr_t)(stack + size)) & ~(uintptr_t)15;
    uintptr_t after_ret = top - 16;           /* 16-aligned at the trampoline's call */
    uint64_t* sp = (uint64_t*)(after_ret - 8 - 6 * 8 - 8);
    uint32_t* fp = (uint32_t*)sp;
    fp[0] = 0x1F80;                            /* MXCSR default */
    fp[1] = 0x037F;                            /* x87 control word default */
    for (int i = 1; i <= 6; i++) sp[i] = 0;   /* r15 r14 r13 r12 rbx rbp */
    sp[7] = (uint64_t)(uintptr_t)dex_g_trampoline;
    return sp;
}
#elif defined(__aarch64__)
__asm__(
    ".text\n"
    ".globl " DEX_G_SYM(dex_g_switch) "\n"
    ".p2align 2\n"
    DEX_G_SYM(dex_g_switch) ":\n"
    "    sub sp, sp, #176\n"
    "    stp x19, x20, [sp, #0]\n    stp x21, x22, [sp, #16]\n    stp x23, x24, [sp, #32]\n"
    "    stp x25, x26, [sp, #48]\n    stp x27, x28, [sp, #64]\n    stp x29, x30, [sp, #80]\n"
    "    stp d8, d9, [sp, #96]\n    stp d10, d11, [sp, #112]\n    stp d12, d13, [sp, #128]\n"
    "    stp d14, d15, [sp, #144]\n"
    "    mov x9, sp\n    str x9, [x0]\n"
    "    mov sp, x1\n"
    "    ldp x19, x20, [sp, #0]\n    ldp x21, x22, [sp, #16]\n    ldp x23, x24, [sp, #32]\n"
    "    ldp x25, x26, [sp, #48]\n    ldp x27, x28, [sp, #64]\n    ldp x29, x30, [sp, #80]\n"
    "    ldp d8, d9, [sp, #96]\n    ldp d10, d11, [sp, #112]\n    ldp d12, d13, [sp, #128]\n"
    "    ldp d14, d15, [sp, #144]\n"
    "    add sp, sp, #176\n"
    "    ret\n"
    ".globl " DEX_G_SYM(dex_g_trampoline) "\n"
    ".p2align 2\n"
    DEX_G_SYM(dex_g_trampoline) ":\n"
    "    bl " DEX_G_SYM(dex_g_task_main) "\n"
    "    brk #0\n");

static void* dex_g_initial_sp(char* stack, size_t size) {
    uintptr_t top = ((uintptr_t)(stack + size)) & ~(uintptr_t)15;
    uint64_t* sp = (uint64_t*)(top - 176);
    memset(sp, 0, 176);
    sp[11] = (uint64_t)(uintptr_t)dex_g_trampoline; /* x30, at [sp, #88] */
    return sp;
}
#else
#error "DEX_GREEN needs x86-64 or arm64"
#endif

/* The worker running this code, read fresh each time: a task that parked may
 * resume on another worker, and a TLS address cached across the park would
 * still name the old one. */
__attribute__((noinline)) static DexGWorker* dex_g_self(void) {
    return dex_g_self_tls;
}

static DexGTask* dex_g_current(void) {
    DexGWorker* w = dex_g_self();
    return w ? w->current : NULL;
}

/* ── Stacks ─────────────────────────────────────────────────────── */

static pthread_mutex_t dex_g_stack_mu = PTHREAD_MUTEX_INITIALIZER;
static char*  dex_g_stack_free;    /* reused stacks, linked through their first word above the canary */
static char*  dex_g_slab;
static size_t dex_g_slab_used = DEX_G_SLAB;
static long   dex_g_guarded;

/* A worker keeps a few finished stacks for its own spawns, so most take and
 * give no lock; the shared list is for the rest. The link lives in the guard
 * page's place when there is none, else just above it. */
static size_t dex_g_page;   /* 4 KB on x86-64, 16 KB on Apple's arm64 */
#define DEX_G_LINK(s) (*(char**)((s) + dex_g_page))

static char* dex_g_stack_take(void) {
    DexGWorker* w = dex_g_self();
    if (w && w->cache) {
        char* s = w->cache;
        w->cache = DEX_G_LINK(s);
        w->cache_len--;
        return s;
    }
    pthread_mutex_lock(&dex_g_stack_mu);
    char* s = dex_g_stack_free;
    if (s) {
        dex_g_stack_free = DEX_G_LINK(s);
    } else {
        if (dex_g_slab_used + DEX_GREEN_STACK > DEX_G_SLAB) {
            void* m = mmap(NULL, DEX_G_SLAB, PROT_READ | PROT_WRITE,
                           MAP_PRIVATE | MAP_ANONYMOUS | MAP_NORESERVE, -1, 0);
            if (m == MAP_FAILED) {
                pthread_mutex_unlock(&dex_g_stack_mu);
                fprintf(stderr, "dex: out of memory for green task stacks\n");
                abort();
            }
            dex_g_slab = (char*)m;
            dex_g_slab_used = 0;
        }
        s = dex_g_slab + dex_g_slab_used;
        dex_g_slab_used += DEX_GREEN_STACK;
        /* A guard page is never resident, and nothing writes a fresh stack's
         * low end, so a parked task costs only the pages it touched at the
         * top. */
        if (dex_g_guarded < DEX_G_GUARDED && mprotect(s, dex_g_page, PROT_NONE) == 0) dex_g_guarded++;
    }
    pthread_mutex_unlock(&dex_g_stack_mu);
    return s;
}

static void dex_g_stack_give(char* s) {
    DexGWorker* w = dex_g_self();
    if (w && w->cache_len < DEX_G_CACHE) {
        DEX_G_LINK(s) = w->cache;
        w->cache = s;
        w->cache_len++;
        return;
    }
    pthread_mutex_lock(&dex_g_stack_mu);
    DEX_G_LINK(s) = dex_g_stack_free;
    dex_g_stack_free = s;
    pthread_mutex_unlock(&dex_g_stack_mu);
}

/* ── Wait lists (a channel's, the timer's) ──────────────────────── */

static void dex_g_enqueue(DexGTask** head, DexGTask** tail, DexGTask* t) {
    t->next = NULL;
    if (*tail) (*tail)->next = t; else *head = t;
    *tail = t;
}

static DexGTask* dex_g_dequeue(DexGTask** head, DexGTask** tail) {
    DexGTask* t = *head;
    if (t) {
        *head = t->next;
        if (!*head) *tail = NULL;
        t->next = NULL;
    }
    return t;
}

/* ── Run queues ─────────────────────────────────────────────────── */

/* Append a chain already linked through next, first to last, in one lock. */
static void dex_g_global_push_list(DexGTask* first, DexGTask* last) {
    last->next = NULL;
    pthread_mutex_lock(&dex_g_global_mu);
    if (dex_g_global_tail) dex_g_global_tail->next = first; else dex_g_global_head = first;
    dex_g_global_tail = last;
    pthread_mutex_unlock(&dex_g_global_mu);
}

static void dex_g_global_push(DexGTask* t) {
    dex_g_global_push_list(t, t);
}

static void dex_g_local_push(DexGWorker* w, DexGTask* t);

/* Take one to run and up to DEX_G_GRAB more into this worker's queue, so a
 * burst from the timer or an overflow costs one lock, not one each. */
static DexGTask* dex_g_global_pop(DexGWorker* w) {
    if (!__atomic_load_n(&dex_g_global_head, __ATOMIC_RELAXED)) return NULL;
    pthread_mutex_lock(&dex_g_global_mu);
    DexGTask* t = dex_g_global_head;
    DexGTask* more = NULL;
    if (t) {
        DexGTask* last = t;
        int n = 0;
        if (w) {
            int share = DEX_G_GRAB;
            while (n < share && last->next) { last = last->next; n++; }
        }
        more = t->next;
        dex_g_global_head = last->next;
        if (!dex_g_global_head) dex_g_global_tail = NULL;
        last->next = NULL;
        if (n == 0) more = NULL;
        t->next = NULL;
    }
    pthread_mutex_unlock(&dex_g_global_mu);
    while (more) {
        DexGTask* next = more->next;
        dex_g_local_push(w, more);
        more = next;
    }
    return t;
}

/* Owner only. A full queue sends half of itself, and t, to the global one. */
static void dex_g_local_push(DexGWorker* w, DexGTask* t) {
    for (;;) {
        uint32_t h = __atomic_load_n(&w->qhead, __ATOMIC_ACQUIRE);
        uint32_t tl = w->qtail;
        if (tl - h < DEX_G_LOCAL) {
            __atomic_store_n(&w->q[tl % DEX_G_LOCAL], t, __ATOMIC_RELAXED);
            __atomic_store_n(&w->qtail, tl + 1, __ATOMIC_RELEASE);
            return;
        }
        uint32_t n = DEX_G_LOCAL / 2;
        DexGTask* moved[DEX_G_LOCAL / 2];
        for (uint32_t i = 0; i < n; i++) moved[i] = __atomic_load_n(&w->q[(h + i) % DEX_G_LOCAL], __ATOMIC_RELAXED);
        if (!__atomic_compare_exchange_n(&w->qhead, &h, h + n, 0, __ATOMIC_RELEASE, __ATOMIC_RELAXED)) continue;
        for (uint32_t i = 0; i + 1 < n; i++) moved[i]->next = moved[i + 1];
        moved[n - 1]->next = t;
        dex_g_global_push_list(moved[0], t);
        return;
    }
}

static DexGTask* dex_g_local_pop(DexGWorker* w) {
    for (;;) {
        uint32_t h = __atomic_load_n(&w->qhead, __ATOMIC_ACQUIRE);
        uint32_t tl = __atomic_load_n(&w->qtail, __ATOMIC_ACQUIRE);
        if (tl == h) return NULL;
        DexGTask* t = __atomic_load_n(&w->q[h % DEX_G_LOCAL], __ATOMIC_RELAXED);
        if (__atomic_compare_exchange_n(&w->qhead, &h, h + 1, 0, __ATOMIC_RELEASE, __ATOMIC_RELAXED)) return t;
    }
}

/* Take half of another worker's queue: one to run, the rest into ours. */
static DexGTask* dex_g_steal(DexGWorker* w) {
    for (int k = 0; k < dex_g_nworkers; k++) {
        DexGWorker* v = &dex_g_workers[(w->rand + (unsigned)k) % (unsigned)dex_g_nworkers];
        if (v == w) continue;
        for (;;) {
            uint32_t h = __atomic_load_n(&v->qhead, __ATOMIC_ACQUIRE);
            uint32_t tl = __atomic_load_n(&v->qtail, __ATOMIC_ACQUIRE);
            uint32_t n = tl - h;
            n = n - n / 2;
            if (n == 0) break;
            if (n > DEX_G_LOCAL / 2) continue;   /* read head and tail across a change */
            DexGTask* got[DEX_G_LOCAL / 2];
            for (uint32_t i = 0; i < n; i++) got[i] = __atomic_load_n(&v->q[(h + i) % DEX_G_LOCAL], __ATOMIC_RELAXED);
            if (!__atomic_compare_exchange_n(&v->qhead, &h, h + n, 0, __ATOMIC_RELEASE, __ATOMIC_RELAXED)) continue;
            for (uint32_t i = 1; i < n; i++) dex_g_local_push(w, got[i]);
            return got[0];
        }
    }
    return NULL;
}

/* Wake a sleeping worker for new work, unless one is already looking (as Go
 * does): a looking worker that finds some wakes the next. */
static void dex_g_wakep(void) {
    __atomic_thread_fence(__ATOMIC_SEQ_CST);
    if (__atomic_load_n(&dex_g_spinning, __ATOMIC_SEQ_CST) > 0) return;
    if (__atomic_load_n(&dex_g_idle, __ATOMIC_SEQ_CST) == 0) return;
    pthread_mutex_lock(&dex_g_idle_mu);
    if (dex_g_idle > 0) pthread_cond_signal(&dex_g_idle_cond);
    pthread_mutex_unlock(&dex_g_idle_mu);
}

/* Make a parked or new task runnable. From a worker it takes the next slot
 * (the one readied runs before older work, and on this core); from any other
 * thread it goes on the global queue. */
static void dex_g_ready(DexGTask* t) {
    DexGWorker* w = dex_g_self();
    if (w) {
        DexGTask* old = w->runnext;
        w->runnext = t;
        if (old) dex_g_local_push(w, old);
    } else {
        dex_g_global_push(t);
    }
    dex_g_wakep();
}

/* Wake the first green task on a wait list; 0 when there was none. */
static int dex_g_wake_one(DexGTask** head, DexGTask** tail) {
    DexGTask* t = dex_g_dequeue(head, tail);
    if (!t) return 0;
    dex_g_ready(t);
    return 1;
}

static void dex_g_wake_all(DexGTask** head, DexGTask** tail) {
    while (dex_g_wake_one(head, tail)) {}
}

static int dex_g_has_work(DexGWorker* w) {
    if (__atomic_load_n(&dex_g_global_head, __ATOMIC_RELAXED)) return 1;
    for (int k = 0; k < dex_g_nworkers; k++) {
        DexGWorker* v = &dex_g_workers[k];
        if (v != w && __atomic_load_n(&v->qtail, __ATOMIC_ACQUIRE) != __atomic_load_n(&v->qhead, __ATOMIC_ACQUIRE)) return 1;
    }
    return 0;
}

static DexGTask* dex_g_find(DexGWorker* w) {
    for (;;) {
        DexGTask* t = w->runnext;
        if (t) { w->runnext = NULL; return t; }
        if ((t = dex_g_local_pop(w))) return t;
        if ((t = dex_g_global_pop(w))) return t;
        w->rand = w->rand * 1103515245u + 12345u;
        if ((t = dex_g_steal(w))) return t;

        /* Look a little longer before sleeping; no more than half the
         * workers at once, and one that finds work wakes another to look. */
        if (__atomic_load_n(&dex_g_spinning, __ATOMIC_RELAXED) * 2 < dex_g_nworkers) {
            __atomic_add_fetch(&dex_g_spinning, 1, __ATOMIC_SEQ_CST);
            for (int i = 0; i < DEX_G_SPIN && !t; i++) {
                if (!(t = dex_g_local_pop(w)) && !(t = dex_g_global_pop(w))) t = dex_g_steal(w);
                if (!t) dex_cpu_relax();
            }
            __atomic_sub_fetch(&dex_g_spinning, 1, __ATOMIC_SEQ_CST);
            if (t) { dex_g_wakep(); return t; }
        }

        pthread_mutex_lock(&dex_g_idle_mu);
        __atomic_add_fetch(&dex_g_idle, 1, __ATOMIC_SEQ_CST);
        __atomic_thread_fence(__ATOMIC_SEQ_CST);
        if (!dex_g_has_work(w) && !w->runnext && __atomic_load_n(&w->qtail, __ATOMIC_ACQUIRE) == __atomic_load_n(&w->qhead, __ATOMIC_ACQUIRE)) {
            pthread_cond_wait(&dex_g_idle_cond, &dex_g_idle_mu);
        }
        __atomic_sub_fetch(&dex_g_idle, 1, __ATOMIC_SEQ_CST);
        pthread_mutex_unlock(&dex_g_idle_mu);
    }
}

/* ── The runtime stacks a task carries ──────────────────────────── */

/* A worker's scheduler runs no Dex code, so its defer, exception and cleanup
 * stacks are empty between tasks: a task that parks takes what it pushed with
 * it, and puts it back on whichever worker resumes it. Usually nothing. */
static void dex_g_save(DexGTask* t) {
#ifdef DEX_DEFER_MAX
    t->defer_n = _dex_defer_top;
    if (t->defer_n) {
        t->defer = (DexClosure**)dex_xmalloc(t->defer_n * sizeof(DexClosure*));
        memcpy(t->defer, _dex_defer_stack, t->defer_n * sizeof(DexClosure*));
        _dex_defer_top = 0;
    }
#endif
#ifdef DEX_MAX_EXCEPTION_DEPTH
    t->exc_top = _dex_exc_top;
    if (t->exc_top >= 0) {
        size_t n = (size_t)t->exc_top + 1;
        t->exc = (DexExceptionFrame*)dex_xmalloc(n * sizeof(DexExceptionFrame));
        memcpy(t->exc, _dex_exc_stack, n * sizeof(DexExceptionFrame));
        _dex_exc_top = -1;
    }
    t->cleanup_n = _dex_cleanup_top;
    if (t->cleanup_n) {
        t->cleanup = (void**)dex_xmalloc(t->cleanup_n * sizeof(void*));
        memcpy(t->cleanup, _dex_cleanup_stack, t->cleanup_n * sizeof(void*));
        _dex_cleanup_top = 0;
    }
#endif
    (void)t;
}

static void dex_g_restore(DexGTask* t) {
#ifdef DEX_DEFER_MAX
    if (t->defer_n) {
        memcpy(_dex_defer_stack, t->defer, t->defer_n * sizeof(DexClosure*));
        free(t->defer);
        t->defer = NULL;
    }
    _dex_defer_top = t->defer_n;
    t->defer_n = 0;
#endif
#ifdef DEX_MAX_EXCEPTION_DEPTH
    if (t->exc_top >= 0 && t->exc) {
        memcpy(_dex_exc_stack, t->exc, ((size_t)t->exc_top + 1) * sizeof(DexExceptionFrame));
        free(t->exc);
        t->exc = NULL;
    }
    _dex_exc_top = t->exc_top;
    t->exc_top = -1;
    if (t->cleanup_n) {
        memcpy(_dex_cleanup_stack, t->cleanup, t->cleanup_n * sizeof(void*));
        free(t->cleanup);
        t->cleanup = NULL;
    }
    _dex_cleanup_top = t->cleanup_n;
    t->cleanup_n = 0;
#endif
    (void)t;
}

/* ── Workers ────────────────────────────────────────────────────── */

static void* dex_g_worker_main(void* arg) {
    DexGWorker* w = (DexGWorker*)arg;
    char alt[DEX_ALTSTACK_SIZE];
    size_t stack = 0;
    pthread_attr_t attr;
    pthread_attr_init(&attr);
    pthread_attr_getstacksize(&attr, &stack);
    pthread_attr_destroy(&attr);
    dex_guard_thread((char*)&stack, stack, alt);
    dex_g_self_tls = w;
    for (;;) {
        DexGTask* t = dex_g_find(w);
        w->current = t;
        w->after = DEX_G_AFTER_NONE;
        dex_g_restore(t);
        dex_g_switch(&w->sched_sp, t->sp);
        /* The task has parked or finished. */
        w->current = NULL;
        if (w->after == DEX_G_AFTER_DONE) {
            dex_g_stack_give(t->stack);
            __atomic_sub_fetch(&dex_g_live, 1, __ATOMIC_SEQ_CST);
            continue;
        }
        dex_g_save(t);
        /* Only now may anyone resume it: its stack is no longer in use here. */
        if (w->after == DEX_G_AFTER_UNLOCK) pthread_mutex_unlock(w->after_mutex);
    }
    return NULL;
}

static void dex_g_start(void) {
    dex_g_page = (size_t)sysconf(_SC_PAGESIZE);
    int n = (int)dex_pool_cpus();
    if (n < 1) n = 1;
    dex_g_nworkers = n;
    dex_g_workers = (DexGWorker*)dex_xcalloc((size_t)n, sizeof(DexGWorker));
    for (int i = 0; i < n; i++) {
        dex_g_workers[i].rand = (unsigned)i * 2654435761u + 1;
    }
    for (int i = 0; i < n; i++) {
        pthread_create(&dex_g_workers[i].thread, NULL, dex_g_worker_main, &dex_g_workers[i]);
        pthread_detach(dex_g_workers[i].thread);
    }
}

static pthread_once_t dex_g_once = PTHREAD_ONCE_INIT;

/* Park the running task until something readies it, unlocking m once it has
 * left its stack (whoever readies it takes m first). */
static void dex_g_park_unlock(pthread_mutex_t* m) {
    DexGWorker* w = dex_g_self();
    DexGTask* t = w->current;
    w->after = DEX_G_AFTER_UNLOCK;
    w->after_mutex = m;
    dex_g_switch(&t->sp, w->sched_sp);
}

void dex_g_task_main(void) {
    DexGWorker* w = dex_g_self();
    DexGTask* t = w->current;
    t->fn(t->arg);
    w = dex_g_self();
    w->after = DEX_G_AFTER_DONE;
    dex_g_switch(&t->sp, w->sched_sp);
    __builtin_unreachable();
}

static void dex_g_spawn(void (*fn)(void*), void* arg) {
    pthread_once(&dex_g_once, dex_g_start);
    char* stack = dex_g_stack_take();
    size_t room = (DEX_GREEN_STACK - sizeof(DexGTask)) & ~(size_t)63;
    DexGTask* t = (DexGTask*)(stack + room);
    memset(t, 0, sizeof(DexGTask));
    t->fn = fn;
    t->arg = arg;
    t->stack = stack;
    t->sp = dex_g_initial_sp(stack, room);
#ifdef DEX_MAX_EXCEPTION_DEPTH
    t->exc_top = -1;
#endif
    __atomic_add_fetch(&dex_g_live, 1, __ATOMIC_SEQ_CST);
    dex_g_ready(t);
}

/* ── Sleep ──────────────────────────────────────────────────────── */

typedef struct { uint64_t at; DexGTask* t; } DexGTimer;

static pthread_mutex_t dex_g_timer_mu = PTHREAD_MUTEX_INITIALIZER;
static pthread_cond_t  dex_g_timer_cond;
static DexGTimer*      dex_g_timers;
static size_t          dex_g_timer_len, dex_g_timer_cap;
static pthread_once_t  dex_g_timer_once = PTHREAD_ONCE_INIT;

static uint64_t dex_g_now_ns(void) {
    struct timespec ts;
    clock_gettime(CLOCK_MONOTONIC, &ts);
    return (uint64_t)ts.tv_sec * 1000000000ull + (uint64_t)ts.tv_nsec;
}

static void dex_g_timer_swap(size_t a, size_t b) {
    DexGTimer x = dex_g_timers[a];
    dex_g_timers[a] = dex_g_timers[b];
    dex_g_timers[b] = x;
}

static void dex_g_timer_pop(void) {
    dex_g_timers[0] = dex_g_timers[--dex_g_timer_len];
    for (size_t i = 0;;) {
        size_t l = 2 * i + 1, r = l + 1, m = i;
        if (l < dex_g_timer_len && dex_g_timers[l].at < dex_g_timers[m].at) m = l;
        if (r < dex_g_timer_len && dex_g_timers[r].at < dex_g_timers[m].at) m = r;
        if (m == i) break;
        dex_g_timer_swap(i, m);
        i = m;
    }
}

/* One thread readies sleepers whose time has come. It sleeps on the monotonic
 * clock until the earliest, or until a sleeper earlier than that arrives. */
static void* dex_g_timer_main(void* arg) {
    (void)arg;
    pthread_mutex_lock(&dex_g_timer_mu);
    for (;;) {
        uint64_t now = dex_g_now_ns();
        DexGTask* first = NULL;
        DexGTask* last = NULL;
        int due = 0;
        while (dex_g_timer_len > 0 && dex_g_timers[0].at <= now) {
            DexGTask* t = dex_g_timers[0].t;
            dex_g_timer_pop();
            t->next = NULL;
            if (last) last->next = t; else first = t;
            last = t;
            due++;
        }
        if (first) {
            dex_g_global_push_list(first, last);
            /* One per worker at most; each that finds work wakes the next. */
            for (int i = 0; i < due && i < dex_g_nworkers; i++) {
                pthread_mutex_lock(&dex_g_idle_mu);
                if (dex_g_idle > 0) pthread_cond_signal(&dex_g_idle_cond);
                pthread_mutex_unlock(&dex_g_idle_mu);
            }
        }
        if (dex_g_timer_len == 0) {
            pthread_cond_wait(&dex_g_timer_cond, &dex_g_timer_mu);
        } else {
            uint64_t at = dex_g_timers[0].at;
            struct timespec until = { (time_t)(at / 1000000000ull), (long)(at % 1000000000ull) };
            pthread_cond_timedwait(&dex_g_timer_cond, &dex_g_timer_mu, &until);
        }
    }
    return NULL;
}

static void dex_g_timer_start(void) {
    pthread_condattr_t ca;
    pthread_condattr_init(&ca);
#ifndef __APPLE__
    pthread_condattr_setclock(&ca, CLOCK_MONOTONIC);
#endif
    pthread_cond_init(&dex_g_timer_cond, &ca);
    pthread_condattr_destroy(&ca);
    pthread_t th;
    pthread_create(&th, NULL, dex_g_timer_main, NULL);
    pthread_detach(th);
}

static void dex_g_sleep(long ms) {
    pthread_once(&dex_g_timer_once, dex_g_timer_start);
    DexGTask* t = dex_g_current();
    pthread_mutex_lock(&dex_g_timer_mu);
    if (dex_g_timer_len == dex_g_timer_cap) {
        dex_g_timer_cap = dex_g_timer_cap ? dex_g_timer_cap * 2 : 1024;
        dex_g_timers = (DexGTimer*)dex_xrealloc(dex_g_timers, dex_g_timer_cap * sizeof(DexGTimer));
    }
    size_t i = dex_g_timer_len++;
    dex_g_timers[i].at = dex_g_now_ns() + (uint64_t)(ms > 0 ? ms : 0) * 1000000ull;
    dex_g_timers[i].t = t;
    while (i > 0 && dex_g_timers[(i - 1) / 2].at > dex_g_timers[i].at) {
        dex_g_timer_swap(i, (i - 1) / 2);
        i = (i - 1) / 2;
    }
    if (i == 0) pthread_cond_signal(&dex_g_timer_cond);
    dex_g_park_unlock(&dex_g_timer_mu);
}

/* ── main and the end of the program ────────────────────────────── */

typedef struct {
    int (*body)(int, char**);
    int argc;
    char** argv;
    int rc;
    int done;
    pthread_mutex_t mu;
    pthread_cond_t cond;
} DexGMain;

static void dex_g_main_task(void* arg) {
    DexGMain* m = (DexGMain*)arg;
    int rc = m->body(m->argc, m->argv);
    pthread_mutex_lock(&m->mu);
    m->rc = rc;
    m->done = 1;
    pthread_cond_signal(&m->cond);
    pthread_mutex_unlock(&m->mu);
}

static int dex_green_main(int (*body)(int, char**), int argc, char** argv) {
    static DexGMain m;
    m.body = body;
    m.argc = argc;
    m.argv = argv;
    pthread_mutex_init(&m.mu, NULL);
    pthread_cond_init(&m.cond, NULL);
    dex_g_spawn(dex_g_main_task, &m);
    pthread_mutex_lock(&m.mu);
    while (!m.done) pthread_cond_wait(&m.cond, &m.mu);
    pthread_mutex_unlock(&m.mu);
    return m.rc;
}

/* What the spawn pool's shutdown means here: wait for every other task. */
static void dex_g_wait_others(void) {
    long self = dex_g_current() ? 1 : 0;
    while (__atomic_load_n(&dex_g_live, __ATOMIC_SEQ_CST) > self) {
        if (self) dex_g_sleep(1); else usleep(1000);
    }
}
