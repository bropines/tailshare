#include "tailshare_ipc.h"
#include <stdio.h>
#include <string.h>

/* Read an already-provisioned client identity from a private stdin stream.
 * Never pass private keys on the command line or log them. */
int main(int argc, char **argv) {
    if (argc != 3) {
        fputs("usage: storage ENDPOINT SERVER_PIN < client.pem\n", stderr);
        return 2;
    }
    char pem[65537];
    size_t n = fread(pem, 1, sizeof pem, stdin);
    uint64_t handle = 0;
    int status = ferror(stdin) ? TS_IPC_INVALID :
        ts_ipc_open(argv[1], strlen(argv[1]), pem, n,
                    argv[2], strlen(argv[2]), 5000, &handle);
    volatile char *wipe = pem;
    for (size_t i = 0; i < n; ++i) wipe[i] = 0;
    if (status != TS_IPC_OK) {
        fprintf(stderr, "open failed (%d)\n", status);
        return 1;
    }
    const char request[] = "{\"method\":\"storage\"}";
    char reply[TS_IPC_REPLY_CAPACITY];
    status = ts_ipc_call(handle, request, sizeof request - 1, 5000,
                         reply, sizeof reply);
    ts_ipc_close(handle);
    if (status != TS_IPC_OK) {
        fprintf(stderr, "call failed (%d)\n", status);
        return 1;
    }
    fputs(reply, stdout);
    return 0;
}
