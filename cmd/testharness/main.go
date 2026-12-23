//go:build unix

// 离线验证动态库 C ABI 契约、注册信息和异常路径缓冲区释放，不读取用户凭证。
package main

/*
#cgo darwin LDFLAGS: -ldl
#cgo linux LDFLAGS: -ldl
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
static void plug_shutdown(cliproxy_plugin_api* api) {
	if (api->shutdown != NULL) {
		api->shutdown();
	}
}

static void plug_set_host(cliproxy_host_api* api, uint32_t version) {
	api->abi_version = version;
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
	"sync/atomic"
	"unsafe"
)

type envelope struct {
	OK     bool            `json:"ok"`
	Result json.RawMessage `json:"result"`
	Error  *struct {
		Code       string `json:"code"`
		Message    string `json:"message"`
		HTTPStatus int    `json:"http_status"`
	} `json:"error"`
}

var (
	hostBufAllocs atomic.Int64
	hostBufFrees  atomic.Int64
)

//export TestHostCallGo
func TestHostCallGo(ctx unsafe.Pointer, method *C.char, req *C.uint8_t, length C.size_t, out *C.cliproxy_buffer) C.int {
	// 故意在非零返回码下填充缓冲区，验证插件不会在异常路径泄漏宿主内存。
	if out != nil {
		msg := []byte(`{"ok":false,"error":{"code":"mock_host_error","message":"simulated failure"}}`)
		out.ptr = C.CBytes(msg)
		out.len = C.size_t(len(msg))
		hostBufAllocs.Add(1)
	}
	return 1
}

//export TestHostFreeGo
func TestHostFreeGo(ptr unsafe.Pointer, length C.size_t) {
	if ptr != nil {
		hostBufFrees.Add(1)
		C.free(ptr)
	}
}

func fail(format string, args ...any) {
	fmt.Fprintf(os.Stderr, "FAIL: "+format+"\n", args...)
	os.Exit(1)
}

func main() {
	if len(os.Args) < 2 {
		fail("usage: testharness <plugin-library-path>")
	}
	cPath := C.CString(os.Args[1])
	defer C.free(unsafe.Pointer(cPath))
	handle := C.plug_open(cPath)
	if handle == nil {
		fail("dlopen failed: %s", C.GoString(C.plug_err()))
	}

	cSym := C.CString("cliproxy_plugin_init")
	defer C.free(unsafe.Pointer(cSym))
	initFn := C.plug_sym(handle, cSym)
	if initFn == nil {
		fail("missing cliproxy_plugin_init")
	}

	// 1) 不兼容的 ABI 版本与空宿主指针必须被拒绝。
	var badHost C.cliproxy_host_api
	C.plug_set_host(&badHost, 999)
	var badPlugin C.cliproxy_plugin_api
	if rc := C.plug_init(initFn, &badHost, &badPlugin); rc == 0 {
		fail("init accepted incompatible abi_version 999")
	}
	if rc := C.plug_init(initFn, nil, &badPlugin); rc == 0 {
		fail("init accepted nil host api")
	}

	// 2) 正常初始化并检查导出表。
	var host C.cliproxy_host_api
	C.plug_set_host(&host, 1)
	var plugin C.cliproxy_plugin_api
	if rc := C.plug_init(initFn, &host, &plugin); rc != 0 {
		fail("init failed: rc=%d", int(rc))
	}
	if uint32(plugin.abi_version) != 1 || plugin.call == nil || plugin.free_buffer == nil || plugin.shutdown == nil {
		fail("incomplete plugin api table: abi=%d", uint32(plugin.abi_version))
	}
	fmt.Printf("init ok: abi=%d\n", uint32(plugin.abi_version))

	call := func(method string, payload []byte) (int, envelope) {
		cMethod := C.CString(method)
		defer C.free(unsafe.Pointer(cMethod))
		var p *C.uint8_t
		if len(payload) > 0 {
			buf := C.CBytes(payload)
			defer C.free(buf)
			p = (*C.uint8_t)(buf)
		}
		var resp C.cliproxy_buffer
		rc := int(C.plug_call(&plugin, cMethod, p, C.size_t(len(payload)), &resp))
		if resp.ptr == nil {
			return rc, envelope{}
		}
		out := C.GoBytes(resp.ptr, C.int(resp.len))
		C.plug_free(&plugin, resp.ptr, resp.len)
		var env envelope
		if err := json.Unmarshal(out, &env); err != nil {
			fail("call %s returned invalid json: %v (%s)", method, err, string(out))
		}
		return rc, env
	}

	// 3) plugin.register
	regReq, _ := json.Marshal(map[string]any{"config_yaml": []byte("auto-checkin: false\n")})
	rc, env := call("plugin.register", regReq)
	if rc != 0 || !env.OK {
		fail("plugin.register failed: rc=%d err=%+v", rc, env.Error)
	}
	fmt.Println("\n== plugin.register ==")
	fmt.Println(pretty(env.Result))

	// 4) 核心方法契约检查。
	for _, m := range []string{"auth.identifier", "executor.identifier", "quota.describe", "model.static"} {
		rc, env := call(m, nil)
		if rc != 0 || !env.OK {
			fail("%s failed: rc=%d err=%+v", m, rc, env.Error)
		}
	}

	// 5) 未知方法应返回错误信封而非崩溃。
	_, unknownEnv := call("unknown.method", nil)
	if unknownEnv.OK || unknownEnv.Error == nil || unknownEnv.Error.Code != "unknown_method" {
		fail("unexpected unknown.method envelope: %+v", unknownEnv)
	}

	// 6) 触发 hostCall 失败路径，确认插件释放了宿主分配的缓冲区。
	modelReq, _ := json.Marshal(map[string]any{
		"AuthProvider": "minimax",
		"StorageJSON":  []byte(`{"type":"minimax","access_token":"dummy"}`),
	})
	rc, env = call("model.for_auth", modelReq)
	if rc != 0 || !env.OK {
		fail("model.for_auth failed: rc=%d err=%+v", rc, env.Error)
	}
	allocs, frees := hostBufAllocs.Load(), hostBufFrees.Load()
	if allocs == 0 {
		fail("expected host callbacks to be exercised during model.for_auth")
	}
	if allocs != frees {
		fail("host buffer leak on error path: allocated=%d freed=%d", allocs, frees)
	}
	fmt.Printf("host buffer check ok: allocated=%d freed=%d\n", allocs, frees)

	// 7) 优雅退场，且 quiesce 后应拒绝新的业务调用。
	rc, env = call("plugin.quiesce", nil)
	if rc != 0 || !env.OK {
		fail("plugin.quiesce failed: rc=%d err=%+v", rc, env.Error)
	}
	_, quiescedEnv := call("model.static", nil)
	if quiescedEnv.OK || quiescedEnv.Error == nil || quiescedEnv.Error.Code != "plugin_quiescing" {
		fail("expected plugin_quiescing after quiesce, got: %+v", quiescedEnv)
	}
	C.plug_shutdown(&plugin)
	fmt.Println("ABI harness passed")
}

func pretty(raw json.RawMessage) string {
	var v any
	if errUnmarshal := json.Unmarshal(raw, &v); errUnmarshal != nil {
		return string(raw)
	}
	out, _ := json.MarshalIndent(v, "", "  ")
	return string(out)
}
