package main

/*
#include <stdint.h>
#include <stdlib.h>

typedef struct {
	void* ptr;
	size_t len;
} cliproxy_buffer;

typedef int (*cliproxy_host_call_fn)(void*, const char*, const uint8_t*, size_t, cliproxy_buffer*);
typedef void (*cliproxy_host_free_fn)(void*, size_t);

typedef struct {
	uint32_t abi_version;
	void* host_ctx;
	cliproxy_host_call_fn call;
	cliproxy_host_free_fn free_buffer;
} cliproxy_host_api;

typedef int (*cliproxy_plugin_call_fn)(char*, uint8_t*, size_t, cliproxy_buffer*);
typedef void (*cliproxy_plugin_free_fn)(void*, size_t);
typedef void (*cliproxy_plugin_shutdown_fn)(void);

typedef struct {
	uint32_t abi_version;
	cliproxy_plugin_call_fn call;
	cliproxy_plugin_free_fn free_buffer;
	cliproxy_plugin_shutdown_fn shutdown;
} cliproxy_plugin_api;

extern int cliproxyPluginCall(char*, uint8_t*, size_t, cliproxy_buffer*);
extern void cliproxyPluginFree(void*, size_t);
extern void cliproxyPluginShutdown(void);

// C 不能直接在 Go 里调用函数指针，这里包一层。
static int mm_host_call(cliproxy_host_api* api, const char* method, const uint8_t* req, size_t len, cliproxy_buffer* out) {
	if (api == NULL || api->call == NULL) {
		return -1;
	}
	return api->call(api->host_ctx, method, req, len, out);
}

static void mm_host_free(cliproxy_host_api* api, void* ptr, size_t len) {
	if (api == NULL || api->free_buffer == NULL || ptr == NULL) {
		return;
	}
	api->free_buffer(ptr, len);
}
*/
import "C"

import (
	"fmt"
	"sync"
	"unsafe"
)

// maxABIBufferLen 限制 size_t 转 C.int 前的上界，避免 >= 2^31 截断为负数触发 C.GoBytes panic。
const maxABIBufferLen = 1<<31 - 1

var (
	hostAPI *C.cliproxy_host_api
	hostMu  sync.RWMutex
)

func init() {
	rawHostCall = cgoHostCall
}

//export cliproxy_plugin_init
func cliproxy_plugin_init(host *C.cliproxy_host_api, plugin *C.cliproxy_plugin_api) (rc C.int) {
	defer func() {
		if r := recover(); r != nil {
			rc = 1
		}
	}()
	if host == nil || plugin == nil || uint32(host.abi_version) != abiVersion {
		return 1
	}
	hostMu.Lock()
	hostAPI = host
	hostMu.Unlock()

	plugin.abi_version = C.uint32_t(abiVersion)
	plugin.call = C.cliproxy_plugin_call_fn(C.cliproxyPluginCall)
	plugin.free_buffer = C.cliproxy_plugin_free_fn(C.cliproxyPluginFree)
	plugin.shutdown = C.cliproxy_plugin_shutdown_fn(C.cliproxyPluginShutdown)
	return 0
}

//export cliproxyPluginCall
func cliproxyPluginCall(method *C.char, request *C.uint8_t, requestLen C.size_t, response *C.cliproxy_buffer) (rc C.int) {
	if response != nil {
		response.ptr = nil
		response.len = 0
	}
	if method == nil {
		writeResponse(response, errorEnvelope("invalid_method", "method is required"))
		return 1
	}
	methodName := C.GoString(method)
	defer func() {
		if r := recover(); r != nil {
			logRecoveredPanic("", methodName, r)
			writeResponse(response, errorEnvelopeWithStatus("plugin_panic", fmt.Sprintf("plugin panic in %s", methodName), 500))
			rc = 1
		}
	}()
	var requestBytes []byte
	if request != nil && requestLen > 0 {
		if requestLen > maxABIBufferLen {
			writeResponse(response, errorEnvelopeWithStatus("invalid_request", "request exceeds maximum size", 413))
			return 0
		}
		requestBytes = C.GoBytes(unsafe.Pointer(request), C.int(requestLen))
	}
	raw, errHandle := handleMethod(methodName, requestBytes)
	if errHandle != nil {
		writeResponse(response, errorEnvelope("plugin_error", errHandle.Error()))
		return 1
	}
	writeResponse(response, raw)
	return 0
}

//export cliproxyPluginFree
func cliproxyPluginFree(ptr unsafe.Pointer, len C.size_t) {
	if ptr != nil {
		C.free(ptr)
	}
}

//export cliproxyPluginShutdown
func cliproxyPluginShutdown() {
	defer func() {
		if r := recover(); r != nil {
			logRecoveredPanic("", "plugin.shutdown", r)
		}
		hostMu.Lock()
		hostAPI = nil
		hostMu.Unlock()
	}()
	quiescePlugin()
}

func writeResponse(response *C.cliproxy_buffer, raw []byte) {
	if response == nil || len(raw) == 0 {
		return
	}
	ptr := C.CBytes(raw)
	if ptr == nil {
		return
	}
	response.ptr = ptr
	response.len = C.size_t(len(raw))
}

func cgoHostCall(method string, raw []byte) ([]byte, error) {
	hostMu.RLock()
	api := hostAPI
	hostMu.RUnlock()
	if api == nil {
		return nil, fmt.Errorf("host api unavailable")
	}
	cMethod := C.CString(method)
	defer C.free(unsafe.Pointer(cMethod))

	var payload *C.uint8_t
	if len(raw) > 0 {
		payload = (*C.uint8_t)(C.CBytes(raw))
		defer C.free(unsafe.Pointer(payload))
	}
	var buf C.cliproxy_buffer
	if rc := C.mm_host_call(api, cMethod, payload, C.size_t(len(raw)), &buf); rc != 0 {
		if buf.ptr != nil {
			C.mm_host_free(api, buf.ptr, buf.len)
		}
		return nil, fmt.Errorf("host call %s failed with code %d", method, int(rc))
	}
	if buf.ptr == nil {
		return nil, nil
	}
	if buf.len > maxABIBufferLen {
		C.mm_host_free(api, buf.ptr, buf.len)
		return nil, fmt.Errorf("host call %s returned oversized buffer", method)
	}
	out := C.GoBytes(buf.ptr, C.int(buf.len))
	C.mm_host_free(api, buf.ptr, buf.len)
	return out, nil
}
