// 离线验证动态库入口和插件注册，不读取用户凭证。
package main

/*
#cgo darwin LDFLAGS: -ldl
#include <dlfcn.h>
#include <stdint.h>
#include <stdlib.h>
#include <string.h>

typedef struct { void* ptr; size_t len; } cliproxy_buffer;
typedef int (*cliproxy_host_call_fn)(void*, const char*, const uint8_t*, size_t, cliproxy_buffer*);
typedef void (*cliproxy_host_free_fn)(void*, size_t);
typedef struct {
	uint32_t abi_version;
	void* host_ctx;
	cliproxy_host_call_fn call;
	cliproxy_host_free_fn free_buffer;
} cliproxy_host_api;

typedef int (*cliproxy_plugin_call_fn)(const char*, const uint8_t*, size_t, cliproxy_buffer*);
typedef void (*cliproxy_plugin_free_fn)(void*, size_t);
typedef void (*cliproxy_plugin_shutdown_fn)(void);

typedef struct {
	uint32_t abi_version;
	cliproxy_plugin_call_fn call;
	cliproxy_plugin_free_fn free_buffer;
	cliproxy_plugin_shutdown_fn shutdown;
} cliproxy_plugin_api;

typedef int (*cliproxy_plugin_init_fn)(const cliproxy_host_api*, cliproxy_plugin_api*);

extern int TestHostCallGo(void* ctx, char* method, uint8_t* req, size_t len, cliproxy_buffer* out);
extern void TestHostFreeGo(void* ptr, size_t len);

static int TestHostCall(void* ctx, const char* method, const uint8_t* req, size_t len, cliproxy_buffer* out) {
	return TestHostCallGo(ctx, (char*)method, (uint8_t*)req, len, out);
}
static void TestHostFree(void* ptr, size_t len) {
	TestHostFreeGo(ptr, len);
}

static void* plug_open(const char* p) { return dlopen(p, RTLD_NOW | RTLD_LOCAL); }
static void* plug_sym(void* h, const char* n) { return dlsym(h, n); }
static const char* plug_err(void) { return dlerror(); }

static int plug_init(void* fn, cliproxy_host_api* host, cliproxy_plugin_api* plug) {
	return ((cliproxy_plugin_init_fn)fn)(host, plug);
}

static int plug_call(cliproxy_plugin_api* api, char* m, uint8_t* req, size_t len, cliproxy_buffer* out) {
	return api->call(m, req, len, out);
}
static void plug_free(cliproxy_plugin_api* api, void* ptr, size_t len) {
	api->free_buffer(ptr, len);
}

static void plug_set_host(cliproxy_host_api* api) {
	api->abi_version = 1;
	api->host_ctx = NULL;
	api->call = TestHostCall;
	api->free_buffer = TestHostFree;
}
*/
import "C"

import (
	"encoding/json"
	"fmt"
	"os"
	"unsafe"
)

type envelope struct {
	OK     bool            `json:"ok"`
	Result json.RawMessage `json:"result"`
	Error  *struct {
		Code    string `json:"code"`
		Message string `json:"message"`
	} `json:"error"`
}

//export TestHostCallGo
func TestHostCallGo(ctx unsafe.Pointer, method *C.char, req *C.uint8_t, length C.size_t, out *C.cliproxy_buffer) C.int {
	return 1
}

//export TestHostFreeGo
func TestHostFreeGo(ptr unsafe.Pointer, length C.size_t) {
	if ptr != nil {
		C.free(ptr)
	}
}

func main() {
	libPath := os.Args[1]
	handle := C.plug_open(C.CString(libPath))
	if handle == nil {
		fmt.Println("dlopen failed:", C.GoString(C.plug_err()))
		os.Exit(1)
	}

	initFn := C.plug_sym(handle, C.CString("cliproxy_plugin_init"))
	if initFn == nil {
		fmt.Println("missing cliproxy_plugin_init")
		os.Exit(1)
	}

	var host C.cliproxy_host_api
	C.plug_set_host(&host)
	var plugin C.cliproxy_plugin_api
	if rc := C.plug_init(initFn, &host, &plugin); rc != 0 {
		fmt.Println("init failed:", rc)
		os.Exit(1)
	}
	fmt.Printf("init ok: abi=%d\n", uint32(plugin.abi_version))

	call := func(method string, payload []byte) []byte {
		var resp C.cliproxy_buffer
		var p *C.uint8_t
		if len(payload) > 0 {
			p = (*C.uint8_t)(C.CBytes(payload))
		}
		rc := C.plug_call(&plugin, C.CString(method), p, C.size_t(len(payload)), &resp)
		if rc != 0 {
			fmt.Printf("  call %s rc=%d\n", method, int(rc))
		}
		if resp.ptr == nil {
			return nil
		}
		out := C.GoBytes(resp.ptr, C.int(resp.len))
		C.plug_free(&plugin, resp.ptr, resp.len)
		return out
	}

	// 1) plugin.register
	raw := call("plugin.register", nil)
	var env envelope
	_ = json.Unmarshal(raw, &env)
	fmt.Println("\n== plugin.register ==")
	fmt.Println(pretty(env.Result))
	if !env.OK {
		os.Exit(1)
	}
}

func pretty(raw json.RawMessage) string {
	var v any
	if errUnmarshal := json.Unmarshal(raw, &v); errUnmarshal != nil {
		return string(raw)
	}
	out, _ := json.MarshalIndent(v, "", "  ")
	return string(out)
}
