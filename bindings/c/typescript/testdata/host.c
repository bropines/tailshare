/* Private integration test harness only. A single trusted parent supplies
 * ephemeral credentials on descriptor 3 and serialized calls on stdin. */
#include "tailshare_ipc.h"
#include <stdio.h>
#include <string.h>

int main(int argc, char **argv) {
    if (argc != 3) return 1;
    FILE *fixture = fdopen(3, "rb");
    if (!fixture) return 1;
    char pem[65536], request[4097], response[TS_IPC_REPLY_CAPACITY];
    size_t n = fread(pem, 1, sizeof(pem), fixture);
    fclose(fixture);
    uint64_t handle = 0;
    int status = ts_ipc_open(argv[1], strlen(argv[1]), pem, n, argv[2], strlen(argv[2]), 5000, &handle);
    explicit_bzero(pem, sizeof(pem));
    if (status != TS_IPC_OK) return 2;
    while (fgets(request, sizeof(request), stdin)) {
        status = ts_ipc_call(handle, request, strlen(request), 5000, response, sizeof(response));
        if (status != TS_IPC_OK) return 3;
        fputs(response, stdout);
        fflush(stdout);
    }
    return ts_ipc_close(handle);
}
