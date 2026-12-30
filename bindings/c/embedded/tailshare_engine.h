#ifndef TAILSHARE_ENGINE_H
#define TAILSHARE_ENGINE_H
#include <stddef.h>
#include <stdint.h>
#ifdef __cplusplus
extern "C" {
#endif

#define TS_ENGINE_ABI_VERSION 1u
#define TS_ENGINE_REQUEST_LIMIT 131072u
#define TS_ENGINE_REPLY_CAPACITY 1048577u

enum ts_engine_status {
    TS_ENGINE_OK = 0, TS_ENGINE_INVALID = 1, TS_ENGINE_CLOSED = 2,
    TS_ENGINE_INIT = 3, TS_ENGINE_BUSY = 4
};

/* All buffers belong to the caller. Input is UTF-8 JSON with byte counts
 * excluding the trailing NUL. See docs/embedded.md for the v1 schema.
 * Handles are process-local. Close each successful open exactly once. */
uint32_t ts_engine_version(void);
int ts_engine_open(const char *config_json, size_t length, uint64_t *handle);
/* Separate reply buffer of at least TS_ENGINE_REPLY_CAPACITY bytes.
 * TS_ENGINE_OK means a NUL-terminated JSON reply. Check its "code".
 * Calls may overlap, but use a single poll consumer per engine. */
int ts_engine_call(uint64_t handle, const char *request_json, size_t length,
                   char *reply, size_t capacity);
int ts_engine_close(uint64_t handle);

#ifdef __cplusplus
}
#endif
#endif
