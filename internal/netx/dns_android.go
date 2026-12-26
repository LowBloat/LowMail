package netx

/*
#cgo LDFLAGS: -ldl

#include <dlfcn.h>
#include <errno.h>
#include <poll.h>
#include <stddef.h>
#include <stdint.h>
#include <stdlib.h>

// The resolver functions of libandroid (android/multinetwork.h) exist since
// Android 10, so they are looked up instead of linked.
typedef int (*nquery_func)(uint64_t network, const char *name, int class, int type, uint32_t flags);
typedef int (*nresult_func)(int fd, int *rcode, uint8_t *answer, size_t size);
typedef void (*cancel_func)(int fd);

static void *android_function(const char *name) {
	void *lib = dlopen("libandroid.so", RTLD_NOW);
	return lib == NULL ? NULL : dlsym(lib, name);
}

// Starts a query on the default network; a descriptor, or a negative errno.
static int lowmail_dns_query(const char *name, int type) {
	nquery_func query = (nquery_func)android_function("android_res_nquery");
	return query == NULL ? -ENOSYS : query(0, name, 1, type, 0);
}

// Waits for the answer: 1 when it is there, 0 when not yet.
static int lowmail_dns_wait(int fd, int milliseconds) {
	struct pollfd p = {.fd = fd, .events = POLLIN};
	int n = poll(&p, 1, milliseconds);
	return n < 0 && errno != EINTR ? -errno : n > 0;
}

// Reads the answer and closes fd; its size, or a negative errno.
static int lowmail_dns_result(int fd, uint8_t *answer, size_t size) {
	nresult_func result = (nresult_func)android_function("android_res_nresult");
	int rcode = 0;
	return result == NULL ? -ENOSYS : result(fd, &rcode, answer, size);
}

static void lowmail_dns_cancel(int fd) {
	cancel_func cancel = (cancel_func)android_function("android_res_cancel");
	if (cancel != NULL) cancel(fd);
}
*/
import "C"

import (
	"context"
	"fmt"
	"syscall"
	"unsafe"
)

func init() { systemQuery = androidQuery }

// androidQuery asks Android's own resolver, which knows the DNS servers of
// the network in use (and a private DNS setting). Before Android 10 it has
// no function for that, and the lookup finds nothing.
func androidQuery(ctx context.Context, name string, recordType uint16) ([]byte, error) {
	cname := C.CString(name)
	defer C.free(unsafe.Pointer(cname))
	fd := C.lowmail_dns_query(cname, C.int(recordType))
	if fd < 0 {
		return nil, fmt.Errorf("DNS query for %s: %w", name, syscall.Errno(-fd))
	}
	for {
		if err := ctx.Err(); err != nil {
			C.lowmail_dns_cancel(fd)
			return nil, err
		}
		switch ready := C.lowmail_dns_wait(fd, 100); {
		case ready < 0:
			C.lowmail_dns_cancel(fd)
			return nil, fmt.Errorf("DNS query for %s: %w", name, syscall.Errno(-ready))
		case ready == 0:
			continue
		}
		answer := make([]byte, 64<<10)
		n := C.lowmail_dns_result(fd, (*C.uint8_t)(unsafe.Pointer(&answer[0])), C.size_t(len(answer)))
		if n < 0 {
			return nil, fmt.Errorf("DNS query for %s: %w", name, syscall.Errno(-n))
		}
		return answer[:n], nil
	}
}
