// SPDX-License-Identifier: BSD-3-Clause
#ifndef TAILSHARE_REPLY_SLOT_H
#define TAILSHARE_REPLY_SLOT_H

#include <stdatomic.h>
#include <stdlib.h>
#include <string.h>
#include "tailshare_engine.h"

// One zero-initialized, demand-paged slot per native addon. Never wait for
// another call (especially poll) and never share a live buffer between calls.
static atomic_flag ts_reply_busy = ATOMIC_FLAG_INIT;
static char ts_reply_idle[TS_ENGINE_REPLY_CAPACITY];

static char *ts_reply_take(void) {
    if (!atomic_flag_test_and_set_explicit(&ts_reply_busy, memory_order_acquire))
        return ts_reply_idle;
    return calloc(TS_ENGINE_REPLY_CAPACITY, 1);
}

static size_t ts_reply_length(const char *buf) {
    const char *end = memchr(buf, 0, TS_ENGINE_REPLY_CAPACITY);
    return end ? (size_t)(end - buf) : TS_ENGINE_REPLY_CAPACITY;
}

static void ts_reply_put(char *buf) {
    if (!buf) return;
    size_t n = ts_reply_length(buf);
    if (buf == ts_reply_idle) {
        memset(buf, 0, n);
        atomic_flag_clear_explicit(&ts_reply_busy, memory_order_release);
    } else {
        volatile char *p = buf;
        while (n--) *p++ = 0;
        free(buf);
    }
}
#endif
