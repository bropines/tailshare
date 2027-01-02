#include "../reply_slot.h"
#include <assert.h>
#include <stdio.h>
#include <stdlib.h>
#include <string.h>

/* argv[1] is an isolated profile configuration JSON supplied by check.sh. */
int main(int argc, char **argv) {
    if (argc != 2 || ts_engine_version() != TS_ENGINE_ABI_VERSION) return 1;
    const char request[] = "{\"op\":\"status\"}";
    uint64_t handle = 0;
    char *reply = ts_reply_take();
    if (!reply) return 1;
    // Simulate overlapping JNI/Node calls. The second call must not wait
    // for the first one, alias it, or reveal bytes from a previous call.
    char *other = ts_reply_take();
    assert(other && reply != other);
    strcpy(reply, "private response");
    ts_reply_put(other);
    assert(strcmp(reply, "private response") == 0);
    ts_reply_put(reply);
    char *reused = ts_reply_take();
    assert(reused == reply);
    for (size_t i = 0; i < sizeof("private response"); i++) assert(!reused[i]);
    memset(reused, 'x', TS_ENGINE_REPLY_CAPACITY);
    assert(ts_reply_length(reused) == TS_ENGINE_REPLY_CAPACITY);
    ts_reply_put(reused);
    reply = ts_reply_take();
    assert(!reply[0] && !reply[TS_ENGINE_REPLY_CAPACITY-1]);
    int rc = ts_engine_open(argv[1], strlen(argv[1]), &handle);
    if (rc != TS_ENGINE_OK) {
        ts_reply_put(reply);
        return 1;
    }
    assert(handle != 0);
    rc = ts_engine_call(handle, request, sizeof(request)-1, reply, TS_ENGINE_REPLY_CAPACITY);
    assert(rc == TS_ENGINE_OK && strstr(reply, "\"code\":\"ok\"") && strstr(reply, "\"pin\":\""));
    assert(ts_engine_call(handle, NULL, 0, reply, TS_ENGINE_REPLY_CAPACITY) == TS_ENGINE_INVALID);
    assert(ts_engine_call(handle, request, sizeof(request)-1, reply, 1) == TS_ENGINE_INVALID);
    assert(ts_engine_call(handle, request, TS_ENGINE_REQUEST_LIMIT+1, reply, TS_ENGINE_REPLY_CAPACITY) == TS_ENGINE_INVALID);
    rc = ts_engine_close(handle);
    assert(rc == TS_ENGINE_OK);
    assert(ts_engine_close(handle) == TS_ENGINE_CLOSED);
    assert(ts_engine_call(handle, request, sizeof(request)-1, reply, TS_ENGINE_REPLY_CAPACITY) == TS_ENGINE_CLOSED);
    ts_reply_put(reply);
    puts("C embedded PASS");
    return 0;
}
