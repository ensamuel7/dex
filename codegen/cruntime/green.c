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
 * A worker is a P (a core's run queue) run by an M (an OS thread). A C call
 * that can block (DEX_G_BLOCKING: curl, a database, a child process, a socket
 * read) marks its P; if the call is still inside after a monitor tick the P
 * goes to another M, and the call's own M, once it returns, finishes the task's
 * turn without one and then waits as a spare. So a blocked call holds a
 * thread, never a core. A Dex
 * mutex that is held parks the task, not the thread.
 *
 * The http server's handlers (with the thread pool, its default) run as green
 * tasks too, one per request.
 *
 * Prototype limits: Linux only; stacks
 * are 256 KB, with a guard page under the first DEX_G_GUARDED only (each costs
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

/* Reserved, not resident: a parked task holds only the pages it touched. The
 * C runtime keeps 64 KB buffers on the stack (a WebSocket frame, a file
 * chunk) under calls into libcurl and OpenSSL, written for 8 MB thread
 * stacks; at 64 KB, ws.receive overran its task's. */
#ifndef DEX_GREEN_STACK
#define DEX_GREEN_STACK (256 * 1024)
#endif
#define DEX_G_SLAB (64u * 1024 * 1024)
#define DEX_G_LOCAL 256
#define DEX_G_SPIN 200
#define DEX_G_CACHE 64
#define DEX_G_GUARDED 4096
#define DEX_G_GRAB 32
#define DEX_G_SYSMON_US 50
#define DEX_G_MAX_M 4096

typedef struct DexGTask {
    void*  sp;
    char*  stack;                 /* lowest address; the task itself sits at the top */
    void (*fn)(void*);
    void*  arg;
    struct DexGTask* next;        /* run queue or wait list, never both */
    void*  wait_addr;             /* the mutex it waits for, on a mutex wait list */
    struct DexGTask* pend_next;   /* woken for a mutex, not yet retried */
    int    woken;
    void*  carry[4];              /* what each carrier saved when it parked */
    int    guarded;               /* its stack has a guard page under it */
    int    leaving;               /* parked but not yet off its stack: not to be resumed */
    void*  asan_fake;             /* ASan's record of it while switched out */
    void*  tsan_fiber;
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

enum { DEX_G_AFTER_NONE, DEX_G_AFTER_PARK, DEX_G_AFTER_DONE };

/* A P's state word: a generation, bumped each time the monitor hands it to
 * another M, above two bits that say whether its M is running a task or in a
 * blocking call. A call that returns compares the whole word, so it never
 * takes back a P that has since been handed on and blocked again. */
#define DEX_G_P_RUN 0
#define DEX_G_P_SYSCALL 1

/* Ms and Ps are each written all the time by their own thread; sharing a
 * cache line with a neighbour made every switch fight over it (ping-pong went
 * from 0.10 s to 0.19 s when Ms became separate small allocations). 128, not
 * 64: x86 fetches lines in adjacent pairs. */
#define DEX_G_LINE 128

typedef struct __attribute__((aligned(DEX_G_LINE))) DexGWorker {       /* a P */
    DexGTask*       runnext;
    /* Go's run queue: only the owner adds, at qtail; anyone takes from qhead
     * with a compare-and-swap, so neither side locks. */
    DexGTask*       q[DEX_G_LOCAL];
    uint32_t        qhead, qtail;
    char*           cache;        /* finished stacks for this worker's next spawns */
    int             cache_len;
    unsigned        rand;
    uint64_t        state;        /* generation << 2 | DEX_G_P_* */
    unsigned long   sys_seq;      /* bumped by every blocking call */
    unsigned long   sys_seen;     /* the monitor's last look */
} DexGWorker;

typedef struct __attribute__((aligned(DEX_G_LINE))) DexGM {            /* an OS thread */
    pthread_t       thread;
    void*           sched_sp;     /* the scheduler loop's context */
    DexGWorker*     p;            /* NULL while spare */
    DexGTask*       current;
    int             after;        /* what the scheduler does once a task has left */

    uint64_t        sys_state;    /* the P's word its blocking call set */
    int             locked;       /* its task runs an event loop: no P, waits as a thread does */
    pthread_cond_t  cond;         /* a spare waits here for a P */
    DexGWorker*     handed;
    struct DexGM*   next_spare;
    char*           stack_hi;     /* its own stack, for the fault handler between tasks */
    size_t          stack_size;
    void*           asan_fake;
    const void*     sched_bottom; /* its own stack, as ASan reports it */
    size_t          sched_size;
    void*           tsan_sched;
} DexGM;

static DexGWorker*     dex_g_workers;
static int             dex_g_nworkers;
static __thread DexGM* dex_g_m_tls;
static int             dex_g_nm;

static pthread_mutex_t dex_g_global_mu __attribute__((aligned(DEX_G_LINE))) = PTHREAD_MUTEX_INITIALIZER;
static DexGTask*       dex_g_global_head;
static DexGTask*       dex_g_global_tail;

static pthread_mutex_t dex_g_idle_mu = PTHREAD_MUTEX_INITIALIZER;
static pthread_cond_t  dex_g_idle_cond = PTHREAD_COND_INITIALIZER;
/* Each on a line of its own: live changes with every spawn and finish, on
 * every core, and the other two are read on every wake. */
static int             dex_g_idle __attribute__((aligned(DEX_G_LINE)));      /* workers asleep */
static int             dex_g_spinning __attribute__((aligned(DEX_G_LINE)));  /* workers looking for work */
static long            dex_g_live __attribute__((aligned(DEX_G_LINE)));      /* tasks started and not finished */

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

/* ── Telling the sanitizers ─────────────────────────────────────── */

/* ASan and TSan follow a thread's stack; a switch to another task's stack
 * looks to them like memory corruption unless they are told. */
#if defined(__SANITIZE_ADDRESS__)
#define DEX_G_ASAN 1
#elif defined(__has_feature)
#if __has_feature(address_sanitizer)
#define DEX_G_ASAN 1
#endif
#endif
#if defined(__SANITIZE_THREAD__)
#define DEX_G_TSAN 1
#elif defined(__has_feature)
#if __has_feature(thread_sanitizer)
#define DEX_G_TSAN 1
#endif
#endif
#ifdef DEX_G_ASAN
void __sanitizer_start_switch_fiber(void** fake_stack_save, const void* bottom, size_t size);
void __sanitizer_finish_switch_fiber(void* fake_stack_save, const void** bottom_old, size_t* size_old);
/* LeakSanitizer scans threads' stacks but not ours: what only a live task's
 * stack pointed to when the program exited (a spawn's handle, say, from a
 * task that called os.exit) was reported as leaked. Each task's stack is a
 * root from its spawn to its end. */
void __lsan_register_root_region(const void* p, size_t size);
void __lsan_unregister_root_region(const void* p, size_t size);
#endif
#ifdef DEX_G_TSAN
void* __tsan_get_current_fiber(void);
void* __tsan_create_fiber(unsigned flags);
void  __tsan_destroy_fiber(void* fiber);
void  __tsan_switch_to_fiber(void* fiber, unsigned flags);
#endif

/* The worker running this code, read fresh each time: a task that parked may
 * resume on another worker, and a TLS address cached across the park would
 * still name the old one. noinline alone is not enough: GCC found the
 * runtime's accessors (`return &x;`) read no memory, called them const, and
 * reused one address across a park, so a task pushed its defers onto another
 * thread's stack and a `defer mu.unlock()` never ran (spawnBlocked hung). The
 * empty volatile asm gives each a side effect, so every call is made. */
__attribute__((noinline)) static DexGM* dex_g_m(void) {
    DexGM** p = &dex_g_m_tls;
    __asm__ volatile("" : "+r"(p));
    return *p;
}

/* The P this thread runs, NULL on a spare or any thread not ours. */
static DexGWorker* dex_g_self(void) {
    DexGM* m = dex_g_m();
    return m ? m->p : NULL;
}

/* The green task this thread runs, NULL for a thread that is not ours or one
 * locked to its task, whose waits then block the thread as they always did. */
static DexGTask* dex_g_current(void) {
    DexGM* m = dex_g_m();
    return m && !m->locked ? m->current : NULL;
}

/* ── Stacks ─────────────────────────────────────────────────────── */

static pthread_mutex_t dex_g_stack_mu = PTHREAD_MUTEX_INITIALIZER;
static char*  dex_g_stack_free;    /* reused stacks, linked through their first word above the canary */
static char*  dex_g_slab;
static size_t dex_g_slab_used = DEX_G_SLAB;
static long   dex_g_guarded;

/* A worker keeps a few finished stacks for its own spawns, so most take and
 * give no lock; the shared list is for the rest. The link lives at the top,
 * where the finished task's record was: that page is already touched, and one
 * at the bottom made every task's stack two resident pages instead of one
 * (100,000 waiting tasks held 830 MB). */
static size_t dex_g_page;   /* 4 KB on x86-64, 16 KB on Apple's arm64 */
#define DEX_G_META 64                       /* the stack's top bytes, never the task's */
#define DEX_G_LINK(s) (*(char**)((s) + DEX_GREEN_STACK - sizeof(char*)))
#define DEX_G_GUARD_MARK(s) (*(unsigned char*)((s) + DEX_GREEN_STACK - 16))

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
    int fresh = -1;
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
        fresh = dex_g_guarded < DEX_G_GUARDED && mprotect(s, dex_g_page, PROT_NONE) == 0;
        if (fresh) dex_g_guarded++;
    }
    pthread_mutex_unlock(&dex_g_stack_mu);
    /* Outside the lock: the first write to a fresh stack faults its top page
     * in, and every spawn queued behind that fault (skynet 0.56 s to 0.95). */
    if (fresh >= 0) DEX_G_GUARD_MARK(s) = (unsigned char)fresh;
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
    /* Atomic: idle workers look at head without the lock. */
    if (dex_g_global_tail) dex_g_global_tail->next = first; else __atomic_store_n(&dex_g_global_head, first, __ATOMIC_RELEASE);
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
        __atomic_store_n(&dex_g_global_head, last->next, __ATOMIC_RELEASE);
        if (!last->next) dex_g_global_tail = NULL;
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

/* Per-thread state of a module green.c cannot name (it comes later in the
 * file): the http server's request in hand and its afterResponse work. Each
 * carrier's save hands back what it held, clearing it, or NULL for nothing;
 * restore puts that back on whichever thread resumes the task. */
#define DEX_G_CARRIERS 4
static void* (*dex_g_carry_save[DEX_G_CARRIERS])(void);
static void  (*dex_g_carry_restore[DEX_G_CARRIERS])(void*);
static int    dex_g_ncarry;
static pthread_mutex_t dex_g_carry_mu = PTHREAD_MUTEX_INITIALIZER;

static void dex_g_carry_register(void* (*save)(void), void (*restore)(void*)) {
    pthread_mutex_lock(&dex_g_carry_mu);
    int n = dex_g_ncarry;
    for (int i = 0; i < n; i++) {
        if (dex_g_carry_save[i] == save) { pthread_mutex_unlock(&dex_g_carry_mu); return; }
    }
    if (n < DEX_G_CARRIERS) {
        dex_g_carry_save[n] = save;
        dex_g_carry_restore[n] = restore;
        __atomic_store_n(&dex_g_ncarry, n + 1, __ATOMIC_RELEASE);
    }
    pthread_mutex_unlock(&dex_g_carry_mu);
}

/* A worker's scheduler runs no Dex code, so its defer, exception and cleanup
 * stacks are empty between tasks: a task that parks takes what it pushed with
 * it, and puts it back on whichever worker resumes it. Usually nothing. */
static void dex_g_save(DexGTask* t) {
    int nc = __atomic_load_n(&dex_g_ncarry, __ATOMIC_ACQUIRE);
    for (int i = 0; i < nc; i++) t->carry[i] = dex_g_carry_save[i]();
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
    int nc = __atomic_load_n(&dex_g_ncarry, __ATOMIC_ACQUIRE);
    for (int i = 0; i < nc; i++) {
        if (t->carry[i]) dex_g_carry_restore[i](t->carry[i]);
        t->carry[i] = NULL;
    }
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

/* Spare Ms: threads whose P went elsewhere while they were in a blocking
 * call. The monitor hands one a P rather than starting a thread. */
static pthread_mutex_t dex_g_spare_mu = PTHREAD_MUTEX_INITIALIZER;
static DexGM*          dex_g_spares;

static void dex_g_get_p(DexGM* m) {
    pthread_mutex_lock(&dex_g_spare_mu);
    m->next_spare = dex_g_spares;
    dex_g_spares = m;
    while (!m->handed) pthread_cond_wait(&m->cond, &dex_g_spare_mu);
    m->p = m->handed;
    m->handed = NULL;
    pthread_mutex_unlock(&dex_g_spare_mu);
}

/* Scheduler to task, on the M's own stack. The fault handler is pointed at the
 * task's stack meanwhile, so running into its guard page reads as a stack
 * overflow. */
static void dex_g_run(DexGM* m, DexGTask* t) {
#ifndef DEX_NO_STACK_GUARD
    _dex_stack_hi = t->stack + DEX_GREEN_STACK;
    _dex_stack_size = DEX_GREEN_STACK;
#endif
#ifdef DEX_G_ASAN
    __sanitizer_start_switch_fiber(&m->asan_fake, t->stack, DEX_GREEN_STACK);
#endif
#ifdef DEX_G_TSAN
    __tsan_switch_to_fiber(t->tsan_fiber, 0);
#endif
    dex_g_switch(&m->sched_sp, t->sp);
#ifdef DEX_G_ASAN
    __sanitizer_finish_switch_fiber(m->asan_fake, NULL, NULL);
#endif
#ifndef DEX_NO_STACK_GUARD
    _dex_stack_hi = m->stack_hi;
    _dex_stack_size = m->stack_size;
#endif
}

/* On the task's stack, each time it starts or resumes. */
static void dex_g_arrived(DexGM* m, DexGTask* t) {
#ifdef DEX_G_ASAN
    __sanitizer_finish_switch_fiber(t->asan_fake, &m->sched_bottom, &m->sched_size);
#endif
    (void)m;
    (void)t;
}

/* Task to scheduler; done when the task will never run again. */
static void dex_g_leave(DexGM* m, DexGTask* t, int done) {
#ifdef DEX_G_ASAN
    __sanitizer_start_switch_fiber(done ? NULL : &t->asan_fake, m->sched_bottom, m->sched_size);
#endif
#ifdef DEX_G_TSAN
    __tsan_switch_to_fiber(m->tsan_sched, 0);
#endif
    (void)done;
    dex_g_switch(&t->sp, m->sched_sp);
}

/* A stack with no guard page under it (past the first DEX_G_GUARDED) is
 * checked each time its task leaves: its lowest word is written only by a
 * task that ran out of room. Reading a page nothing wrote costs no memory. */
static void dex_g_check_stack(DexGTask* t) {
    if (!t->guarded && *(volatile uint64_t*)t->stack != 0) {
        fprintf(stderr, "dex: a green task overflowed its %d KB stack\n", DEX_GREEN_STACK / 1024);
        abort();
    }
}

static void* dex_g_m_main(void* arg) {
    DexGM* m = (DexGM*)arg;
    char alt[DEX_ALTSTACK_SIZE];
    size_t stack = 0;
    pthread_attr_t attr;
    pthread_attr_init(&attr);
    pthread_attr_getstacksize(&attr, &stack);
    pthread_attr_destroy(&attr);
    dex_guard_thread((char*)&stack, stack, alt);
    m->stack_hi = (char*)&stack;
    m->stack_size = stack;
#ifdef DEX_G_TSAN
    m->tsan_sched = __tsan_get_current_fiber();
#endif
    dex_g_m_tls = m;
    for (;;) {
        if (!m->p) dex_g_get_p(m);
        DexGTask* t = dex_g_find(m->p);
        m->current = t;
        m->after = DEX_G_AFTER_NONE;
        /* Readied by a wake that came in while it was still switching out:
         * wait for its M to finish saving it, then restore. (ThreadSanitizer
         * found the restore had come first.) */
        while (__atomic_load_n(&t->leaving, __ATOMIC_ACQUIRE)) dex_cpu_relax();
        dex_g_restore(t);
        dex_g_run(m, t);
        /* The task has parked or finished. */
        m->current = NULL;
        m->locked = 0;
        dex_g_check_stack(t);
        if (m->after == DEX_G_AFTER_DONE) {
#ifdef DEX_G_TSAN
            __tsan_destroy_fiber(t->tsan_fiber);
#endif
#ifdef DEX_G_ASAN
            __lsan_unregister_root_region(t->stack, DEX_GREEN_STACK);
#endif
            dex_g_stack_give(t->stack);
            __atomic_sub_fetch(&dex_g_live, 1, __ATOMIC_SEQ_CST);
            continue;
        }
        dex_g_save(t);
        /* Only now may anyone resume it: its stack is no longer in use here. */
        __atomic_store_n(&t->leaving, 0, __ATOMIC_RELEASE);
    }
    return NULL;
}

static void* dex_g_aligned_zero(size_t size) {
    size = (size + DEX_G_LINE - 1) & ~(size_t)(DEX_G_LINE - 1);
    void* mem = aligned_alloc(DEX_G_LINE, size);
    if (!mem) {
        fprintf(stderr, "dex: out of memory\n");
        abort();
    }
    memset(mem, 0, size);
    return mem;
}

static DexGM* dex_g_new_m(DexGWorker* p) {
    DexGM* m = (DexGM*)dex_g_aligned_zero(sizeof(DexGM));
    m->p = p;
    pthread_cond_init(&m->cond, NULL);
    __atomic_add_fetch(&dex_g_nm, 1, __ATOMIC_RELAXED);
    if (pthread_create(&m->thread, NULL, dex_g_m_main, m) != 0) return NULL;
    pthread_detach(m->thread);
    return m;
}

/* Give p, just taken from a blocked M, to a spare or a new one. */
static void dex_g_handoff(DexGWorker* p) {
    pthread_mutex_lock(&dex_g_spare_mu);
    DexGM* m = dex_g_spares;
    if (m) {
        dex_g_spares = m->next_spare;
        m->handed = p;
        pthread_cond_signal(&m->cond);
        pthread_mutex_unlock(&dex_g_spare_mu);
        return;
    }
    pthread_mutex_unlock(&dex_g_spare_mu);
    dex_g_new_m(p);
}

/* ── Blocking calls ─────────────────────────────────────────────── */

static int             dex_g_in_syscall __attribute__((aligned(DEX_G_LINE)));  /* calls inside, across all Ps */
static pthread_mutex_t dex_g_sysmon_mu = PTHREAD_MUTEX_INITIALIZER;
static pthread_cond_t  dex_g_sysmon_cond = PTHREAD_COND_INITIALIZER;

/* Every tick while a blocking call is inside, take the P of any call that was
 * already inside at the last tick and give it to another M. Sleeps otherwise. */
static void* dex_g_sysmon(void* arg) {
    (void)arg;
    for (;;) {
        pthread_mutex_lock(&dex_g_sysmon_mu);
        while (__atomic_load_n(&dex_g_in_syscall, __ATOMIC_ACQUIRE) == 0) {
            pthread_cond_wait(&dex_g_sysmon_cond, &dex_g_sysmon_mu);
        }
        pthread_mutex_unlock(&dex_g_sysmon_mu);
        usleep(DEX_G_SYSMON_US);
        for (int i = 0; i < dex_g_nworkers; i++) {
            DexGWorker* p = &dex_g_workers[i];
            uint64_t st = __atomic_load_n(&p->state, __ATOMIC_ACQUIRE);
            if ((st & 3) != DEX_G_P_SYSCALL) continue;
            unsigned long seq = __atomic_load_n(&p->sys_seq, __ATOMIC_ACQUIRE);
            if (seq != p->sys_seen) {
                p->sys_seen = seq;
                continue;
            }
            if (__atomic_load_n(&dex_g_nm, __ATOMIC_RELAXED) >= DEX_G_MAX_M) continue;
            uint64_t next = (((st >> 2) + 1) << 2) | DEX_G_P_RUN;
            if (__atomic_compare_exchange_n(&p->state, &st, next, 0, __ATOMIC_ACQ_REL, __ATOMIC_ACQUIRE)) {
                dex_g_handoff(p);
            }
        }
    }
    return NULL;
}

/* Before a C call that may block. Returns whether it marked a P, for the
 * matching dex_g_block_exit. A call known to wait (slow: the network, a
 * database round trip, a child) gives its P away at once when other work is
 * queued on it, rather than after the monitor's tick: four subtasks that each
 * made a 2 ms call otherwise started one tick apart. */
static int dex_g_block_enter_how(int slow) {
    DexGM* m = dex_g_m();
    if (!m || !m->current || !m->p || m->locked) return 0;
    DexGWorker* p = m->p;
    uint64_t st = __atomic_load_n(&p->state, __ATOMIC_RELAXED);
    if (slow && __atomic_load_n(&dex_g_nm, __ATOMIC_RELAXED) < DEX_G_MAX_M &&
        (p->runnext || __atomic_load_n(&p->qtail, __ATOMIC_ACQUIRE) != __atomic_load_n(&p->qhead, __ATOMIC_ACQUIRE))) {
        m->sys_state = (st & ~(uint64_t)3) | DEX_G_P_SYSCALL;
        __atomic_store_n(&p->state, (((st >> 2) + 1) << 2) | DEX_G_P_RUN, __ATOMIC_RELEASE);
        dex_g_handoff(p);
        return 2;   /* already handed on: the exit's compare fails, as it should */
    }
    m->sys_state = (st & ~(uint64_t)3) | DEX_G_P_SYSCALL;
    __atomic_add_fetch(&p->sys_seq, 1, __ATOMIC_RELAXED);
    __atomic_store_n(&p->state, m->sys_state, __ATOMIC_RELEASE);
    if (__atomic_fetch_add(&dex_g_in_syscall, 1, __ATOMIC_ACQ_REL) == 0) {
        pthread_mutex_lock(&dex_g_sysmon_mu);
        pthread_cond_signal(&dex_g_sysmon_cond);
        pthread_mutex_unlock(&dex_g_sysmon_mu);
    }
    return 1;
}

/* After it. Keeps the P if the monitor left it. If not, the task carries on
 * here without one until it next parks or ends, and then this M becomes a
 * spare. It must not stop to wait for a P: the call may have been made under
 * a lock of the runtime's own (the database pool's), and the Ms that hold
 * every P may be waiting for that very lock. */
static void dex_g_block_exit(int marked) {
    if (!marked) return;
    DexGM* m = dex_g_m();
    DexGWorker* p = m->p;
    if (marked == 2) {
        m->p = NULL;
        return;
    }
    __atomic_sub_fetch(&dex_g_in_syscall, 1, __ATOMIC_ACQ_REL);
    uint64_t expect = m->sys_state;
    uint64_t run = (expect & ~(uint64_t)3) | DEX_G_P_RUN;
    if (!__atomic_compare_exchange_n(&p->state, &expect, run, 0, __ATOMIC_ACQ_REL, __ATOMIC_ACQUIRE)) m->p = NULL;
}

/* DEX_G_BLOCKING for calls that wait (the network, a database round trip, a
 * child process); DEX_G_MAYBLOCK for ones that are often quick (an SQLite
 * step, a lock of the runtime's own), which wait for the monitor's tick. */
/* For a task about to run an event loop (http.listen, ws.listen), which
 * never returns: it gives up its P and keeps this thread, as Go's
 * LockOSThread does. The loop's own per-thread state (its epoll, its
 * connections) then never moves, and the handlers it spawns go to the global
 * queue for the Ps to run. */
static void dex_g_lock_thread(void) {
    DexGM* m = dex_g_m();
    if (!m || !m->current || m->locked) return;
    m->locked = 1;
    DexGWorker* p = m->p;
    if (!p) return;
    uint64_t st = __atomic_load_n(&p->state, __ATOMIC_ACQUIRE);
    __atomic_store_n(&p->state, (((st >> 2) + 1) << 2) | DEX_G_P_RUN, __ATOMIC_RELEASE);
    m->p = NULL;
    dex_g_handoff(p);
}

#define DEX_G_BLOCKING(call) ({ int _dex_gb = dex_g_block_enter_how(1); \
    __typeof__(call) _dex_gr = (call); dex_g_block_exit(_dex_gb); _dex_gr; })
#define DEX_G_MAYBLOCK(call) ({ int _dex_gb = dex_g_block_enter_how(0); \
    __typeof__(call) _dex_gr = (call); dex_g_block_exit(_dex_gb); _dex_gr; })

static void dex_g_start(void) {
    dex_g_page = (size_t)sysconf(_SC_PAGESIZE);
    int n = (int)dex_pool_cpus();
    if (n < 1) n = 1;
    dex_g_nworkers = n;
    dex_g_workers = (DexGWorker*)dex_g_aligned_zero((size_t)n * sizeof(DexGWorker));
    for (int i = 0; i < n; i++) {
        dex_g_workers[i].rand = (unsigned)i * 2654435761u + 1;
    }
    for (int i = 0; i < n; i++) dex_g_new_m(&dex_g_workers[i]);
    pthread_t th;
    pthread_create(&th, NULL, dex_g_sysmon, NULL);
    pthread_detach(th);
}

static pthread_once_t dex_g_once = PTHREAD_ONCE_INIT;

/* Park the running task until something readies it, unlocking mu (which guards
 * the list it waits on, so whoever readies it holds mu first). It unlocks mu
 * itself, before leaving its stack, and is marked leaving until the scheduler
 * has saved it, so a wake that comes in between only waits for that. The
 * scheduler used to unlock mu after the switch, which was the same thread but
 * not the same stack: ThreadSanitizer saw every park as an unlock by another
 * thread. */
static void dex_g_park_unlock(pthread_mutex_t* mu) {
    DexGM* m = dex_g_m();
    DexGTask* t = m->current;
    if (m->p && (__atomic_load_n(&m->p->state, __ATOMIC_RELAXED) & 3) != DEX_G_P_RUN) {
        fprintf(stderr, "dex: a green task parked inside a blocking call\n");
        abort();
    }
    m->after = DEX_G_AFTER_PARK;
    __atomic_store_n(&t->leaving, 1, __ATOMIC_RELAXED);
    pthread_mutex_unlock(mu);
    dex_g_leave(m, t, 0);
    dex_g_arrived(dex_g_m(), t);
}

void dex_g_task_main(void) {
    DexGM* m = dex_g_m();
    DexGTask* t = m->current;
    dex_g_arrived(m, t);
    t->fn(t->arg);
    m = dex_g_m();
    m->after = DEX_G_AFTER_DONE;
    dex_g_leave(m, t, 1);
    __builtin_unreachable();
}

/* ── Mutex ──────────────────────────────────────────────────────── */

/* A Dex mutex is a pthread mutex in place, so its waiters cannot live in it:
 * they wait on one of these lists, picked by the mutex's address (as futexes
 * and Go's semaphores do). An unlock that finds no waiters takes no lock. */
#define DEX_G_MUTEX_BUCKETS 256
/* Spin before parking as Go's mutex does: four tries 30 pauses apart. 1,000
 * tasks contending took 84 ms (64 tries a pause apart 237, 16x8 153, 32x16
 * 175; OS threads 91, Go 135): longer spins only fight over the lock's line. */
#ifndef DEX_G_MSPIN_ROUNDS
#define DEX_G_MSPIN_ROUNDS 4
#endif
#ifndef DEX_G_MSPIN_PAUSE
#define DEX_G_MSPIN_PAUSE 30
#endif

typedef struct {
    pthread_mutex_t mu;
    DexGTask* head;
    DexGTask* tail;
    DexGTask* pending;   /* woken, not yet back to try: unlocks of the same mutex wake no more */
    int waiters;
} DexGMutexBucket;

static DexGMutexBucket dex_g_mutex_buckets[DEX_G_MUTEX_BUCKETS];
static pthread_once_t  dex_g_mutex_once = PTHREAD_ONCE_INIT;

static void dex_g_mutex_init(void) {
    for (int i = 0; i < DEX_G_MUTEX_BUCKETS; i++) pthread_mutex_init(&dex_g_mutex_buckets[i].mu, NULL);
}

static DexGMutexBucket* dex_g_mutex_bucket(void* addr) {
    uintptr_t a = (uintptr_t)addr;
    return &dex_g_mutex_buckets[((a >> 4) ^ (a >> 12)) % DEX_G_MUTEX_BUCKETS];
}

static void dex_g_mutex_lock(pthread_mutex_t* mx) {
    if (pthread_mutex_trylock(mx) == 0) return;
    DexGTask* me = dex_g_current();
    if (!me) {
        pthread_mutex_lock(mx);
        return;
    }
    for (int i = 0; i < DEX_G_MSPIN_ROUNDS; i++) {
        for (int k = 0; k < DEX_G_MSPIN_PAUSE; k++) dex_cpu_relax();
        if (pthread_mutex_trylock(mx) == 0) return;
    }
    pthread_once(&dex_g_mutex_once, dex_g_mutex_init);
    DexGMutexBucket* b = dex_g_mutex_bucket(mx);
    for (;;) {
        pthread_mutex_lock(&b->mu);
        if (me->woken) {
            DexGTask** at = &b->pending;
            while (*at && *at != me) at = &(*at)->pend_next;
            if (*at) *at = me->pend_next;
            me->woken = 0;
        }
        /* Counted before the last try, so an unlock that lands between them
         * sees a waiter and comes to this list. */
        __atomic_add_fetch(&b->waiters, 1, __ATOMIC_SEQ_CST);
        if (pthread_mutex_trylock(mx) == 0) {
            __atomic_sub_fetch(&b->waiters, 1, __ATOMIC_SEQ_CST);
            pthread_mutex_unlock(&b->mu);
            return;
        }
        me->wait_addr = mx;
        dex_g_enqueue(&b->head, &b->tail, me);
        dex_g_park_unlock(&b->mu);
    }
}

static void dex_g_mutex_unlock(pthread_mutex_t* mx) {
    pthread_mutex_unlock(mx);
    DexGMutexBucket* b = dex_g_mutex_bucket(mx);
    __atomic_thread_fence(__ATOMIC_SEQ_CST);
    if (__atomic_load_n(&b->waiters, __ATOMIC_SEQ_CST) == 0) return;
    pthread_mutex_lock(&b->mu);
    /* One woken waiter at a time per mutex (Go's mutexWoken): with a short
     * critical section, every unlock waking another left tasks waking only to
     * find it taken again, four times slower than a plain lock. */
    for (DexGTask* w = b->pending; w; w = w->pend_next) {
        if (w->wait_addr == mx) {
            pthread_mutex_unlock(&b->mu);
            return;
        }
    }
    DexGTask* prev = NULL;
    for (DexGTask* t = b->head; t; prev = t, t = t->next) {
        if (t->wait_addr != mx) continue;
        if (prev) prev->next = t->next; else b->head = t->next;
        if (b->tail == t) b->tail = prev;
        t->next = NULL;
        __atomic_sub_fetch(&b->waiters, 1, __ATOMIC_SEQ_CST);
        t->woken = 1;
        t->pend_next = b->pending;
        b->pending = t;
        dex_g_ready(t);
        break;
    }
    pthread_mutex_unlock(&b->mu);
}

static void dex_g_spawn(void (*fn)(void*), void* arg) {
    pthread_once(&dex_g_once, dex_g_start);
    char* stack = dex_g_stack_take();
    size_t room = (DEX_GREEN_STACK - DEX_G_META - sizeof(DexGTask)) & ~(size_t)63;
    DexGTask* t = (DexGTask*)(stack + room);
    memset(t, 0, sizeof(DexGTask));
    t->fn = fn;
    t->arg = arg;
    t->stack = stack;
    t->guarded = DEX_G_GUARD_MARK(stack);
#ifdef DEX_G_TSAN
    t->tsan_fiber = __tsan_create_fiber(0);
#endif
#ifdef DEX_G_ASAN
    __lsan_register_root_region(stack, DEX_GREEN_STACK);
#endif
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
#if defined(__APPLE__)
            uint64_t wait = at > now ? at - now : 0;
            struct timespec rel = { (time_t)(wait / 1000000000ull), (long)(wait % 1000000000ull) };
            pthread_cond_timedwait_relative_np(&dex_g_timer_cond, &dex_g_timer_mu, &rel);
#else
            struct timespec until = { (time_t)(at / 1000000000ull), (long)(at % 1000000000ull) };
            pthread_cond_timedwait(&dex_g_timer_cond, &dex_g_timer_mu, &until);
#endif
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
