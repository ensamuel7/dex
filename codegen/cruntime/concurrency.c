// DexLang Concurrency Runtime
// Provides channels and task handles using pthreads.

#include <pthread.h>
#include <stdlib.h>
#include <string.h>
#include <time.h>

// Threads waiting to send on a full channel. The spawn pool's monitor leaves
// them out: they wait on a receiver in this process, not on the outside world,
// so another thread would only wait beside them (10,000 spawns gathering on
// one channel grew to 4,094 threads).
#define DEX_HAS_CHANNELS 1
static int dex_chan_full_waiters = 0;

// === Channel (blocking bounded queue) ===
typedef struct {
    DexObjHeader hdr;
    void* data;
    int elem_size;
    int cap;
    int len;
    int head;
    int tail;
    int closed;
    pthread_mutex_t lock;
    pthread_cond_t not_empty;
    pthread_cond_t not_full;
    // Releases what an element holds. A value sent and never received, such as
    // a result that came after its receiver gave up waiting, is still owned by
    // the channel and has to go with it.
    void (*cleanup)(void*);
} DexChan;

static void dex_chan_destroy(void* ptr) {
    DexChan* ch = (DexChan*)ptr;
    if (ch->cleanup) {
        for (int i = 0; i < ch->len; i++) {
            ch->cleanup((char*)ch->data + ((ch->head + i) % ch->cap) * ch->elem_size);
        }
    }
    pthread_mutex_destroy(&ch->lock);
    pthread_cond_destroy(&ch->not_empty);
    pthread_cond_destroy(&ch->not_full);
    free(ch->data);
}

static void dex_chan_ptr_elem_cleanup(void* ptr) {
    dex_release(*(void**)ptr);
}

DexChan* dex_chan_new(int elem_size, int cap, void (*cleanup)(void*)) {
    DexChan* ch = (DexChan*)dex_obj_alloc(sizeof(DexChan), dex_chan_destroy);
    ch->cleanup = cleanup;
    ch->elem_size = elem_size;
    ch->cap = cap;
    ch->len = 0;
    ch->head = 0;
    ch->tail = 0;
    ch->closed = 0;
    ch->data = dex_xmallocarray((size_t)cap, (size_t)elem_size);
    DEX_PF_BUF_SET(ch, (size_t)elem_size * cap);
    pthread_mutex_init(&ch->lock, NULL);
    pthread_cond_init(&ch->not_empty, NULL);
    pthread_cond_init(&ch->not_full, NULL);
    return ch;
}

void dex_chan_send(DexChan* ch, void* val) {
    pthread_mutex_lock(&ch->lock);
    if (ch->len == ch->cap && !ch->closed) {
        __atomic_add_fetch(&dex_chan_full_waiters, 1, __ATOMIC_RELAXED);
        while (ch->len == ch->cap && !ch->closed) {
            pthread_cond_wait(&ch->not_full, &ch->lock);
        }
        __atomic_sub_fetch(&dex_chan_full_waiters, 1, __ATOMIC_RELAXED);
    }
    if (ch->closed) {
        pthread_mutex_unlock(&ch->lock);
        return;
    }
    memcpy((char*)ch->data + ch->tail * ch->elem_size, val, ch->elem_size);
    ch->tail = (ch->tail + 1) % ch->cap;
    ch->len++;
    pthread_cond_signal(&ch->not_empty);
    pthread_mutex_unlock(&ch->lock);
}

void dex_chan_recv(DexChan* ch, void* out) {
    pthread_mutex_lock(&ch->lock);
    while (ch->len == 0 && !ch->closed) {
        pthread_cond_wait(&ch->not_empty, &ch->lock);
    }
    if (ch->len == 0 && ch->closed) {
        memset(out, 0, ch->elem_size);
        pthread_mutex_unlock(&ch->lock);
        return;
    }
    memcpy(out, (char*)ch->data + ch->head * ch->elem_size, ch->elem_size);
    ch->head = (ch->head + 1) % ch->cap;
    ch->len--;
    pthread_cond_signal(&ch->not_full);
    pthread_mutex_unlock(&ch->lock);
}

// Waits at most ms milliseconds for a value. Returns 1 with the value in out, or
// 0 when none arrived in time or the channel is closed and empty. ms <= 0 only
// takes a value already there.
int dex_chan_recv_for(DexChan* ch, void* out, int ms) {
    struct timespec until;
    clock_gettime(CLOCK_REALTIME, &until);
    if (ms > 0) {
        until.tv_sec += ms / 1000;
        until.tv_nsec += (long)(ms % 1000) * 1000000L;
        if (until.tv_nsec >= 1000000000L) {
            until.tv_sec++;
            until.tv_nsec -= 1000000000L;
        }
    }
    pthread_mutex_lock(&ch->lock);
    while (ch->len == 0 && !ch->closed && ms > 0) {
        if (pthread_cond_timedwait(&ch->not_empty, &ch->lock, &until) != 0) {
            break;
        }
    }
    if (ch->len == 0) {
        pthread_mutex_unlock(&ch->lock);
        return 0;
    }
    memcpy(out, (char*)ch->data + ch->head * ch->elem_size, ch->elem_size);
    ch->head = (ch->head + 1) % ch->cap;
    ch->len--;
    pthread_cond_signal(&ch->not_full);
    pthread_mutex_unlock(&ch->lock);
    return 1;
}

void dex_chan_close(DexChan* ch) {
    pthread_mutex_lock(&ch->lock);
    ch->closed = 1;
    pthread_cond_broadcast(&ch->not_empty);
    pthread_cond_broadcast(&ch->not_full);
    pthread_mutex_unlock(&ch->lock);
}
