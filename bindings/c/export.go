package main

/*
#include <stdint.h>
#include <stddef.h>
typedef const char *ts_ipc_input;
*/
import "C"

import (
	"context"
	"time"
	"unsafe"

	"github.com/bropines/tailshare/ipc"
)

const maxTimeoutMS = 24 * 60 * 60 * 1000

//export ts_ipc_open
func ts_ipc_open(endpoint C.ts_ipc_input, elen C.size_t, key C.ts_ipc_input, klen C.size_t, pin C.ts_ipc_input, plen C.size_t, ms C.uint32_t, handle *C.uint64_t) C.int {
	if handle == nil {
		return invalid
	}
	*handle = 0
	if endpoint == nil || key == nil || pin == nil || elen == 0 || elen > 4096 || klen == 0 || klen > 64<<10 || plen != 64 || ms == 0 || ms > maxTimeoutMS {
		return invalid
	}
	pem := C.GoBytes(unsafe.Pointer(key), C.int(klen))
	defer clear(pem)
	ctx, cancel := context.WithTimeout(context.Background(), time.Duration(ms)*time.Millisecond)
	defer cancel()
	id, code := openSession(ctx, C.GoStringN(endpoint, C.int(elen)), pem, C.GoStringN(pin, C.int(plen)))
	*handle = C.uint64_t(id)
	return C.int(code)
}

//export ts_ipc_call
func ts_ipc_call(handle C.uint64_t, req C.ts_ipc_input, length C.size_t, ms C.uint32_t, reply *C.char, capacity C.size_t) C.int {
	if reply == nil || capacity < ipc.MaxLine+1 {
		return invalid
	}
	*reply = 0
	if req == nil || length == 0 || length > ipc.MaxLine || ms == 0 || ms > maxTimeoutMS {
		return invalid
	}
	s := lookup(uint64(handle))
	if s == nil {
		return closed
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Duration(ms)*time.Millisecond)
	defer cancel()
	data, status := s.call(ctx, C.GoBytes(unsafe.Pointer(req), C.int(length)))
	if status == ok {
		buf := unsafe.Slice((*byte)(unsafe.Pointer(reply)), ipc.MaxLine+1)
		copy(buf, data)
		buf[len(data)] = 0
	}
	return C.int(status)
}

//export ts_ipc_close
func ts_ipc_close(handle C.uint64_t) C.int { return C.int(closeSession(uint64(handle))) }

func main() {}
