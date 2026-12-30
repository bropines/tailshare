#include "../tailshare_engine.h"
#include <assert.h>
#include <stdio.h>
#include <stdlib.h>
#include <string.h>

/* argv[1] is an isolated profile configuration JSON supplied by check.sh. */
int main(int argc, char **argv) {
    if (argc != 2 || ts_engine_version() != TS_ENGINE_ABI_VERSION) return 1;
    const char request[] = "{\"op\":\"status\"}";
    uint64_t handle = 0;
    char *reply = malloc(TS_ENGINE_REPLY_CAPACITY);
    if (!reply) return 1;
    int rc = ts_engine_open(argv[1], strlen(argv[1]), &handle);
    if (rc != TS_ENGINE_OK) {
        free(reply);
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
    free(reply);
    puts("C embedded PASS");
    return 0;
}
