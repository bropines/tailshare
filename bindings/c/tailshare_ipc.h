#ifndef TAILSHARE_IPC_H
#define TAILSHARE_IPC_H

#include <stdint.h>
#include <stddef.h>

#ifdef __cplusplus
extern "C" {
#endif

enum ts_ipc_status {
    TS_IPC_OK = 0, TS_IPC_INVALID = 1, TS_IPC_CLOSED = 2,
    TS_IPC_AUTH = 3, TS_IPC_TRANSPORT = 4, TS_IPC_TIMEOUT = 5,
    TS_IPC_BUSY = 6
};

#define TS_IPC_REPLY_CAPACITY 4097u

/* Use byte counts excluding any trailing NUL. The caller owns all buffers.
 * Pass a provisioned client certificate and private key in one PEM buffer.
 * server_pin is a lowercase SHA-256 leaf fingerprint (64 hex bytes).
 * timeout_ms is mandatory, in the range [1, 86400000]. */
int ts_ipc_open(const char *endpoint, size_t endpoint_len,
                const char *client_pem, size_t client_pem_len,
                const char *server_pin, size_t server_pin_len,
                uint32_t timeout_ms, uint64_t *handle);

/* Thread-safe. Request is one IPC JSON object without v and id.
 * On TS_IPC_OK parse the reply's code. The returned line includes LF and
 * a terminating NUL. Use distinct buffers for request and reply.
 * A timeout does not establish whether a command took effect. */
int ts_ipc_call(uint64_t handle, const char *request, size_t request_len,
                uint32_t timeout_ms, char *reply, size_t reply_capacity);

/* Interrupts outstanding calls. Close every successfully opened handle. */
int ts_ipc_close(uint64_t handle);

#ifdef __cplusplus
}
#endif
#endif
