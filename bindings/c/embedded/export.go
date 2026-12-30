// Package main builds a direct, in-process SDK, separate from the IPC client.
package main

/*
#include <stdint.h>
#include <stddef.h>
typedef const char *ts_engine_input;
*/
import "C"

import (
	"encoding/json"
	"unsafe"
)

const requestLimit = 131072
const replyCapacity = 1048577

//export ts_engine_version
func ts_engine_version() C.uint32_t { return 1 }

//export ts_engine_open
func ts_engine_open(config C.ts_engine_input, n C.size_t, out *C.uint64_t) C.int {
	if out == nil {
		return invalid
	}
	*out = 0
	if config == nil || n == 0 || n > requestLimit {
		return invalid
	}
	handle, code := open(C.GoBytes(unsafe.Pointer(config), C.int(n)))
	*out = C.uint64_t(handle)
	return C.int(code)
}

//export ts_engine_call
func ts_engine_call(handle C.uint64_t, req C.ts_engine_input, n C.size_t, reply *C.char, capacity C.size_t) C.int {
	if reply == nil || capacity < replyCapacity {
		return invalid
	}
	*reply = 0
	if req == nil || n == 0 || n > requestLimit {
		return invalid
	}
	s := lookup(uint64(handle))
	if s == nil {
		return closed
	}
	r := s.call(C.GoBytes(unsafe.Pointer(req), C.int(n)))
	data, err := json.Marshal(r)
	if err != nil || len(data) >= replyCapacity {
		return invalid
	}
	b := unsafe.Slice((*byte)(unsafe.Pointer(reply)), replyCapacity)
	copy(b, data)
	b[len(data)] = 0
	return ok
}

//export ts_engine_close
func ts_engine_close(handle C.uint64_t) C.int { return C.int(shutdown(uint64(handle))) }
func main()                                   {}
