package runtime

import (
	"bytes"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func compileHarness(t *testing.T, program string) string {
	return compileHarnessWithFlags(t, program, "-pthread")
}

func compileHarnessWithFlags(t *testing.T, program string, extraFlags ...string) string {
	t.Helper()
	if runtime.GOOS != "linux" || runtime.GOARCH != "amd64" {
		t.Skip("runtime integration tests currently target Linux x86-64")
	}
	clang, err := exec.LookPath("clang")
	if err != nil {
		t.Skip("clang is unavailable")
	}
	dir := t.TempDir()
	runtimePath := filepath.Join(dir, "runtime.c")
	headerPath := filepath.Join(dir, "runtime.h")
	programPath := filepath.Join(dir, "harness.c")
	executable := filepath.Join(dir, "harness")
	if err := os.WriteFile(runtimePath, Source, 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(headerPath, Header, 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(programPath, []byte(currentRuntimeABI(program)), 0600); err != nil {
		t.Fatal(err)
	}
	args := []string{"-std=c11", "-Wall", "-Wextra", "-Werror"}
	args = append(args, extraFlags...)
	args = append(args, programPath, runtimePath, "-o", executable)
	cmd := exec.Command(clang, args...)
	if output, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("compile runtime harness: %v\n%s", err, output)
	}
	return executable
}

func currentRuntimeABI(program string) string {
	return strings.ReplaceAll(program, "vexrt_init(5)", fmt.Sprintf("vexrt_init(%d)", ABIVersion))
}

func TestRuntimeWriteAllSyscallBehavior(t *testing.T) {
	if runtime.GOOS != "linux" || runtime.GOARCH != "amd64" {
		t.Skip("runtime integration tests currently target Linux x86-64")
	}
	clang, err := exec.LookPath("clang")
	if err != nil {
		t.Skip("clang is unavailable")
	}
	for _, test := range []struct {
		name, actions, wantData string
		size, wantErr           int
	}{
		{"partial and EINTR", "3e3", "abcdef", 6, 0},
		{"zero progress", "0", "", 6, 5},
		{"system error", "r", "", 6, 32},
		{"error without errno", "z", "", 6, 5},
		{"empty succeeds", "", "", 0, 0},
	} {
		t.Run(test.name, func(t *testing.T) {
			dir := t.TempDir()
			seam := `long vexrt_test_write(int, const void *, unsigned long);
#define VEXRT_WRITE_CALL vexrt_test_write
`
			if err := os.WriteFile(filepath.Join(dir, "seam.h"), []byte(seam), 0600); err != nil {
				t.Fatal(err)
			}
			program := `#include <sys/types.h>
#include "runtime.h"
#include <errno.h>
#include <string.h>
static const char *actions = "` + test.actions + `";
static size_t action_at;
static char output[64];
static size_t output_len;
ssize_t vexrt_test_write(int fd, const void *buffer, size_t count) {
    (void)fd;
    char action = actions[action_at++];
    if (action == 'e') { errno = EINTR; return -1; }
    if (action == 'r') { errno = EPIPE; return -1; }
    if (action == 'z') { errno = 0; return -1; }
    if (action == '0') return 0;
    size_t amount = (size_t)(action - '0');
    if (amount > count) amount = count;
    memcpy(output + output_len, buffer, amount); output_len += amount; return (ssize_t)amount;
}

int main(void) {
    vexrt_init(5);
    const char *text = "abcdef";
    int result = vexrt_io_write_all(text, ` + fmt.Sprint(test.size) + `);
    if (result != ` + fmt.Sprint(test.wantErr) + `) return 10;
    if (output_len != ` + fmt.Sprint(len(test.wantData)) + ` || memcmp(output, "` + test.wantData + `", output_len) != 0) return 11;
    vexrt_shutdown();
    return 0;
}`
			runtimePath := filepath.Join(dir, "runtime.c")
			headerPath := filepath.Join(dir, "runtime.h")
			programPath := filepath.Join(dir, "harness.c")
			executable := filepath.Join(dir, "harness")
			for path, data := range map[string][]byte{runtimePath: Source, headerPath: Header, programPath: []byte(currentRuntimeABI(program))} {
				if err := os.WriteFile(path, data, 0600); err != nil {
					t.Fatal(err)
				}
			}
			cmd := exec.Command(clang, "-std=c11", "-Wall", "-Wextra", "-Werror", "-pthread", "-include", filepath.Join(dir, "seam.h"), programPath, runtimePath, "-o", executable)
			if output, err := cmd.CombinedOutput(); err != nil {
				t.Fatalf("compile syscall-seam harness: %v\n%s", err, output)
			}
			if output, err := exec.Command(executable).CombinedOutput(); err != nil {
				t.Fatalf("write_all harness: %v output=%q", err, output)
			}
		})
	}
}

func TestRuntimeWriteAllStderrSyscallBehavior(t *testing.T) {
	if runtime.GOOS != "linux" || runtime.GOARCH != "amd64" {
		t.Skip("runtime integration tests currently target Linux x86-64")
	}
	clang, err := exec.LookPath("clang")
	if err != nil {
		t.Skip("clang is unavailable")
	}
	dir := t.TempDir()
	seam := `long vexrt_test_write(int, const void *, unsigned long);
#define VEXRT_WRITE_CALL vexrt_test_write
`
	if err := os.WriteFile(filepath.Join(dir, "seam.h"), []byte(seam), 0600); err != nil {
		t.Fatal(err)
	}
	program := `#include <sys/types.h>
#include "runtime.h"
#include <errno.h>
#include <string.h>
#include <unistd.h>
static int calls, bad_fd;
static unsigned char output[8];
static size_t output_len;
ssize_t vexrt_test_write(int fd, const void *buffer, size_t count) {
    if (fd != STDERR_FILENO) bad_fd = 1;
    if (calls++ == 0) { errno = EINTR; return -1; }
    size_t amount = count > 2 ? 2 : count;
    memcpy(output + output_len, buffer, amount); output_len += amount;
    return (ssize_t)amount;
}
int main(void) {
    vexrt_init(5);
    const char message[] = "error!";
    int result = vexrt_io_write_all_stderr(message, sizeof(message) - 1);
    int valid = result == 0 && !bad_fd && calls == 4 && output_len == sizeof(message) - 1 &&
        memcmp(output, message, sizeof(message) - 1) == 0;
    vexrt_shutdown();
    return valid ? 0 : 1;
}`
	runtimePath := filepath.Join(dir, "runtime.c")
	headerPath := filepath.Join(dir, "runtime.h")
	programPath := filepath.Join(dir, "harness.c")
	executable := filepath.Join(dir, "harness")
	for path, data := range map[string][]byte{runtimePath: Source, headerPath: Header, programPath: []byte(currentRuntimeABI(program))} {
		if err := os.WriteFile(path, data, 0600); err != nil {
			t.Fatal(err)
		}
	}
	cmd := exec.Command(clang, "-std=c11", "-Wall", "-Wextra", "-Werror", "-pthread", "-include", filepath.Join(dir, "seam.h"), programPath, runtimePath, "-o", executable)
	if output, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("compile stderr syscall-seam harness: %v\n%s", err, output)
	}
	if output, err := exec.Command(executable).CombinedOutput(); err != nil {
		t.Fatalf("write_all_stderr syscall contract failed: %v output=%q", err, output)
	}
}

func TestRuntimeWriteAllWritesStdout(t *testing.T) {
	program := `#include "runtime.h"
int main(void) {
    vexrt_init(5);
    const unsigned char text[] = "Vex output\n";
    int32_t result = vexrt_io_write_all(text, sizeof(text) - 1);
    vexrt_shutdown();
    return result == 0 ? 0 : 1;
}`
	executable := compileHarness(t, program)
	output, err := exec.Command(executable).CombinedOutput()
	if err != nil || string(output) != "Vex output\n" {
		t.Fatalf("write_all stdout result: err=%v output=%q", err, output)
	}
}

func TestRuntimeWriteAllPreservesArbitraryBytes(t *testing.T) {
	program := `#include "runtime.h"
int main(void) {
    vexrt_init(5);
    const unsigned char bytes[] = {0xff, 0x00, 'A', 0x80};
    int32_t result = vexrt_io_write_all(bytes, sizeof(bytes));
    vexrt_shutdown();
    return result == 0 ? 0 : 1;
}`
	executable := compileHarness(t, program)
	output, err := exec.Command(executable).Output()
	if err != nil {
		t.Fatalf("write arbitrary bytes: %v output=%v", err, output)
	}
	want := []byte{0xff, 0x00, 'A', 0x80}
	if !bytes.Equal(output, want) {
		t.Fatalf("write_all changed arbitrary bytes: got %v, want %v", output, want)
	}
}

func TestRuntimeWriteAllWritesStderr(t *testing.T) {
	program := `#include "runtime.h"
#include <string.h>
#include <unistd.h>
int main(void) {
    int descriptors[2];
    if (pipe(descriptors) != 0) return 1;
    int saved_stderr = dup(STDERR_FILENO);
    if (saved_stderr < 0 || dup2(descriptors[1], STDERR_FILENO) < 0) return 2;
    close(descriptors[1]);
    vexrt_init(5);
    const char message[] = "Vex error output\n";
    if (vexrt_io_write_all_stderr(message, sizeof(message) - 1) != 0) return 3;
    vexrt_shutdown();
    if (dup2(saved_stderr, STDERR_FILENO) < 0) return 4;
    close(saved_stderr);
    char received[sizeof(message)] = {0};
    ssize_t count = read(descriptors[0], received, sizeof(received));
    close(descriptors[0]);
    return count == (ssize_t)(sizeof(message) - 1) &&
        memcmp(received, message, sizeof(message) - 1) == 0 ? 0 : 5;
}`
	executable := compileHarness(t, program)
	if output, err := exec.Command(executable).CombinedOutput(); err != nil {
		t.Fatalf("write_all stderr result: err=%v output=%q", err, output)
	}
}

func TestRuntimeOSArgumentViewsPreserveBytesAndBounds(t *testing.T) {
	program := `#include "runtime.h"
#include <string.h>
int main(void) {
    char executable[] = "vex";
    char invalid_utf8[] = {(char)0xff, 'x', 0};
    char empty[] = "";
    char *arguments[] = {executable, invalid_utf8, empty};
    vexrt_init(5);
    if (vexrt_os_argument_count() != 0) return 1;
    vexrt_os_set_arguments(3, arguments);
    if (vexrt_os_argument_count() != 3) return 2;
    VexString value = {NULL, 99};
    if (vexrt_os_argument(0, &value) != 1 || value.len != 3 || memcmp(value.data, "vex", 3) != 0) return 3;
    if (vexrt_os_argument(1, &value) != 1 || value.len != 2 || value.data[0] != 0xff || value.data[1] != 'x') return 4;
    if (vexrt_os_argument(2, &value) != 1 || value.data == NULL || value.len != 0) return 5;
    value.data = (const unsigned char *)"stale"; value.len = 5;
    if (vexrt_os_argument(3, &value) != 0 || value.data != NULL || value.len != 0) return 6;
    vexrt_shutdown();
    return 0;
}`
	executable := compileHarness(t, program)
	if output, err := exec.Command(executable).CombinedOutput(); err != nil {
		t.Fatalf("OS argument view contract failed: %v output=%q", err, output)
	}
}

func TestRuntimeOSEnvironmentCopiesBytesAndRejectsInvalidNames(t *testing.T) {
	program := `#define _POSIX_C_SOURCE 200809L
#include "runtime.h"
#include <stdlib.h>
#include <string.h>
int main(void) {
    unsigned char original[] = {(unsigned char)0xff, 'x', 0};
    if (setenv("VEX_RUNTIME_TEST_ENV", (const char *)original, 1) != 0) return 1;
    vexrt_init(5);
    const unsigned char key[] = "VEX_RUNTIME_TEST_ENV";
    size_t name_len = sizeof(key) - 1;
    VexString value = {NULL, 99};
    if (vexrt_os_environment(key, 0, name_len, &value) != 1 || value.len != 2 ||
        value.data[0] != 0xff || value.data[1] != 'x') return 2;
    const unsigned char *rooted = value.data;
    VexRoot root;
    vexrt_root_push(&root, (void **)&rooted);
    if (setenv("VEX_RUNTIME_TEST_ENV", "changed", 1) != 0) return 3;
    vexrt_collect();
    if (rooted[0] != 0xff || rooted[1] != 'x') return 4;
    vexrt_root_pop(&root);
    const unsigned char empty[] = "";
    value.data = (const unsigned char *)"stale"; value.len = 5;
    if (vexrt_os_environment(empty, 0, 0, &value) != 0 || value.data != NULL || value.len != 0) return 5;
    const unsigned char invalid[] = {'A', '=', 'B'};
    if (vexrt_os_environment(invalid, 0, sizeof(invalid), &value) != 0) return 6;
    const unsigned char missing[] = "VEX_RUNTIME_TEST_NOT_PRESENT_92741";
    if (vexrt_os_environment(missing, 0, sizeof(missing) - 1, &value) != 0) return 7;
    if (setenv("VEX_RUNTIME_TEST_EMPTY", "", 1) != 0) return 8;
    const unsigned char empty_key[] = "VEX_RUNTIME_TEST_EMPTY";
    if (vexrt_os_environment(empty_key, 0, sizeof(empty_key) - 1, &value) != 1 || value.data == NULL || value.len != 0) return 9;
    vexrt_shutdown();
    return 0;
}`
	executable := compileHarness(t, program)
	if output, err := exec.Command(executable).CombinedOutput(); err != nil {
		t.Fatalf("OS environment copy contract failed: %v output=%q", err, output)
	}
}

func TestRuntimeWriteAllRejectsNullNonemptyInput(t *testing.T) {
	program := `#include "runtime.h"
#include <errno.h>
int main(void) {
    vexrt_init(5);
    int32_t result = vexrt_io_write_all(NULL, 1);
    vexrt_shutdown();
    return result == EINVAL ? 0 : 1;
}`
	executable := compileHarness(t, program)
	if output, err := exec.Command(executable).CombinedOutput(); err != nil {
		t.Fatalf("write_all null-input result: err=%v output=%q", err, output)
	}
}

func TestRuntimeWriteAllReturnsEPIPEForClosedStdoutPipe(t *testing.T) {
	program := `#define _POSIX_C_SOURCE 200809L
#include "runtime.h"
#include <errno.h>
#include <pthread.h>
#include <signal.h>
#include <unistd.h>
int main(void) {
    signal(SIGPIPE, SIG_DFL);
    int pipe_fds[2];
    if (pipe(pipe_fds) != 0) return 1;
    close(pipe_fds[0]);
    if (dup2(pipe_fds[1], STDOUT_FILENO) < 0) return 2;
    close(pipe_fds[1]);
    vexrt_init(5);
    int32_t result = vexrt_io_write_all("x", 1);
    sigset_t restored_mask;
    if (pthread_sigmask(SIG_SETMASK, NULL, &restored_mask) != 0) return 4;
    if (sigismember(&restored_mask, SIGPIPE) != 0) return 5;
    vexrt_shutdown();
    return result == EPIPE ? 0 : 3;
}`
	executable := compileHarness(t, program)
	if output, err := exec.Command(executable).CombinedOutput(); err != nil {
		t.Fatalf("write_all closed-pipe result: err=%v output=%q", err, output)
	}
}

func TestRuntimeReadSomeSyscallBehavior(t *testing.T) {
	if runtime.GOOS != "linux" || runtime.GOARCH != "amd64" {
		t.Skip("runtime integration tests currently target Linux x86-64")
	}
	clang, err := exec.LookPath("clang")
	if err != nil {
		t.Skip("clang is unavailable")
	}
	for _, test := range []struct {
		name, actions, wantData         string
		capacity, wantResult, wantCalls int
		nullBuffer                      bool
	}{
		{"short read", "3", "abc", 6, 3, 1, false},
		{"retry EINTR", "e2", "ab", 6, 2, 2, false},
		{"EOF", "n", "", 6, 0, 1, false},
		{"zero capacity", "", "", 0, 0, 0, false},
		{"system error", "r", "", 6, -11, 1, false},
		{"error without errno", "z", "", 6, -5, 1, false},
		{"null nonempty buffer", "", "", 1, -22, 0, true},
	} {
		t.Run(test.name, func(t *testing.T) {
			dir := t.TempDir()
			seam := `long vexrt_test_read(int, void *, unsigned long);
#define VEXRT_READ_CALL vexrt_test_read
`
			if err := os.WriteFile(filepath.Join(dir, "seam.h"), []byte(seam), 0600); err != nil {
				t.Fatal(err)
			}
			buffer := "buffer"
			if test.nullBuffer {
				buffer = "NULL"
			}
			program := `#include <sys/types.h>
#include "runtime.h"
#include <errno.h>
#include <string.h>
static const char *actions = "` + test.actions + `";
static size_t action_at;
static size_t calls;
static size_t input_at;
static const char input[] = "abcdef";
ssize_t vexrt_test_read(int fd, void *buffer, size_t count) {
    (void)fd; ++calls;
    char action = actions[action_at++];
    if (action == 'e') { errno = EINTR; return -1; }
    if (action == 'r') { errno = EAGAIN; return -1; }
    if (action == 'z') { errno = 0; return -1; }
    if (action == 'n') return 0;
    size_t amount = (size_t)(action - '0');
    if (amount > count) amount = count;
    memcpy(buffer, input + input_at, amount); input_at += amount;
    return (ssize_t)amount;
}
int main(void) {
    vexrt_init(5);
    unsigned char buffer[16] = {0};
    int64_t result = vexrt_io_read_some(` + buffer + `, ` + fmt.Sprint(test.capacity) + `);
    if (result != ` + fmt.Sprint(test.wantResult) + `) return 10;
    if (calls != ` + fmt.Sprint(test.wantCalls) + `) return 11;
    if (memcmp(buffer, "` + test.wantData + `", ` + fmt.Sprint(len(test.wantData)) + `) != 0) return 12;
    vexrt_shutdown();
    return 0;
}`
			runtimePath := filepath.Join(dir, "runtime.c")
			headerPath := filepath.Join(dir, "runtime.h")
			programPath := filepath.Join(dir, "harness.c")
			executable := filepath.Join(dir, "harness")
			for path, data := range map[string][]byte{runtimePath: Source, headerPath: Header, programPath: []byte(currentRuntimeABI(program))} {
				if err := os.WriteFile(path, data, 0600); err != nil {
					t.Fatal(err)
				}
			}
			cmd := exec.Command(clang, "-std=c11", "-Wall", "-Wextra", "-Werror", "-include", filepath.Join(dir, "seam.h"), programPath, runtimePath, "-o", executable)
			if output, err := cmd.CombinedOutput(); err != nil {
				t.Fatalf("compile read-seam harness: %v\n%s", err, output)
			}
			if output, err := exec.Command(executable).CombinedOutput(); err != nil {
				t.Fatalf("read_some harness: %v output=%q", err, output)
			}
		})
	}
}

func TestRuntimeFSReadFileSyscallContract(t *testing.T) {
	if runtime.GOOS != "linux" || runtime.GOARCH != "amd64" {
		t.Skip("runtime integration tests currently target Linux x86-64")
	}
	if _, err := exec.LookPath("clang"); err != nil {
		t.Skip("clang is unavailable")
	}
	dir := t.TempDir()
	seam := `int vexrt_test_fs_open(const char *, int);
long vexrt_test_fs_read(int, void *, unsigned long);
int vexrt_test_fs_fstat(int, void *);
int vexrt_test_fs_close(int);
#define VEXRT_FS_OPEN_CALL vexrt_test_fs_open
#define VEXRT_FS_READ_CALL vexrt_test_fs_read
#define VEXRT_FS_FSTAT_CALL vexrt_test_fs_fstat
#define VEXRT_FS_CLOSE_CALL vexrt_test_fs_close
`
	seamPath := filepath.Join(dir, "seam.h")
	if err := os.WriteFile(seamPath, []byte(seam), 0600); err != nil {
		t.Fatal(err)
	}
	program := `#define _GNU_SOURCE
#include <sys/types.h>
#include "runtime.h"
#include <errno.h>
#include <fcntl.h>
#include <limits.h>
#include <stdint.h>
#include <string.h>
#include <sys/stat.h>

static const unsigned char expected_path[] = {'f', 0xff, 'x'};
static const unsigned char contents[] = {0xff, 0x00, 0x41, 0x80};
static const unsigned char path_data[] = {0x91, 'f', 0xff, 'x', 0x92};
static const char *actions;
static size_t action_at, input_at, read_calls, open_calls, close_calls;
static int open_error, close_error, empty_path;
static int non_regular;

int vexrt_test_fs_open(const char *path, int flags) {
    ++open_calls;
    if ((flags & O_ACCMODE) != O_RDONLY || (flags & O_CLOEXEC) == 0 || (flags & O_NONBLOCK) == 0) { errno = EINVAL; return -1; }
    if (empty_path) { if (path[0] != 0) { errno = EINVAL; return -1; } errno = ENOENT; return -1; }
    else if (strlen(path) != sizeof(expected_path) || memcmp(path, expected_path, sizeof(expected_path)) != 0) { errno = EINVAL; return -1; }
    if (open_error != 0) { errno = open_error; return -1; }
    return 17;
}


long vexrt_test_fs_read(int fd, void *buffer, size_t count) {
    (void)fd; ++read_calls;
    char action = actions[action_at];
    if (action == 0) return 0;
    ++action_at;
    if (action == 'e') { errno = EINTR; return -1; }
    if (action == 'r') { errno = EACCES; return -1; }
    size_t amount = (size_t)(action - '0');
    if (amount > count) amount = count;
    if (amount > sizeof(contents) - input_at) amount = sizeof(contents) - input_at;
    memcpy(buffer, contents + input_at, amount); input_at += amount;
    return (long)amount;
}

int vexrt_test_fs_fstat(int fd, void *opaque) {
    if (fd != 17) { errno = EBADF; return -1; }
    struct stat *metadata = (struct stat *)opaque;
    memset(metadata, 0, sizeof(*metadata));
    metadata->st_mode = non_regular ? S_IFIFO : S_IFREG;
    return 0;
}

int vexrt_test_fs_close(int fd) {
    if (fd != 17) return EINVAL;
    ++close_calls;
    if (close_error != 0) { errno = close_error; return -1; }
    return 0;
}

static void reset(const char *next_actions) {
    actions = next_actions; action_at = input_at = read_calls = open_calls = close_calls = 0;
    open_error = close_error = empty_path = non_regular = 0;
}

int main(void) {
    vexrt_init(5);
    VexString result = {0};
    VexRoot root;
    void *root_slot = NULL;
    vexrt_root_push(&root, &root_slot);

    reset("e21");
    if (vexrt_fs_read_file(path_data, 1, 3, 3, &result) != 0) return 10;
    if (result.len != 3 || memcmp(result.data, contents, 3) != 0 || read_calls != 4 || close_calls != 1) return 11;
    root_slot = (void *)result.data;
    vexrt_collect();
    if (memcmp(root_slot, contents, 3) != 0) return 12;

    reset("21");
    if (vexrt_fs_read_file(path_data, 1, 3, 2, &result) != EFBIG) return 13;
    if (result.data != NULL || result.len != 0 || read_calls != 2 || close_calls != 1) return 14;

    reset("");
    if (vexrt_fs_read_file(path_data, 1, 3, 0, &result) != 0 || result.len != 0 || close_calls != 1) return 15;

    reset("1");
    if (vexrt_fs_read_file(path_data, 1, 3, 0, &result) != EFBIG || close_calls != 1) return 16;

    reset("1r"); close_error = EIO;
    if (vexrt_fs_read_file(path_data, 1, 3, 4, &result) != EACCES || close_calls != 1) return 17;

    reset(""); close_error = EIO;
    if (vexrt_fs_read_file(path_data, 1, 3, 4, &result) != EIO || close_calls != 1) return 18;

    reset("1"); close_error = EIO;
    if (vexrt_fs_read_file(path_data, 1, 3, 0, &result) != EFBIG || close_calls != 1) return 19;

    reset(""); non_regular = 1;
    if (vexrt_fs_read_file(path_data, 1, 3, 4, &result) != EINVAL || read_calls != 0 || close_calls != 1) return 26;

    reset(""); open_error = ENOENT;
    if (vexrt_fs_read_file(path_data, 1, 3, 4, &result) != ENOENT || read_calls != 0 || close_calls != 0) return 20;

    reset(""); empty_path = 1;
    if (vexrt_fs_read_file(NULL, 0, 0, 4, &result) != ENOENT || open_calls != 1 || close_calls != 0) return 21;

    reset("");
    const unsigned char nul_path[] = {'a', 0, 'b'};
    if (vexrt_fs_read_file(nul_path, 0, sizeof(nul_path), 4, &result) != EINVAL || open_calls != 0) return 22;

    reset("");
    unsigned char long_path[PATH_MAX] = {0};
    if (vexrt_fs_read_file(long_path, 0, sizeof(long_path), 4, &result) != ENAMETOOLONG || open_calls != 0) return 23;

    reset("");
    if (vexrt_fs_read_file(path_data, SIZE_MAX, 1, 4, &result) != EINVAL || open_calls != 0) return 24;
    if (vexrt_fs_read_file(path_data, 1, 3, 4, NULL) != EINVAL || open_calls != 0) return 25;
    if (vexrt_fs_read_file(path_data, 1, 3, UINT64_MAX, &result) != EOVERFLOW || open_calls != 0) return 27;

    vexrt_root_pop(&root);
    vexrt_shutdown();
    return 0;
}`
	runtimePath := filepath.Join(dir, "runtime.c")
	headerPath := filepath.Join(dir, "runtime.h")
	programPath := filepath.Join(dir, "harness.c")
	executable := filepath.Join(dir, "harness")
	for path, data := range map[string][]byte{runtimePath: Source, headerPath: Header, programPath: []byte(currentRuntimeABI(program))} {
		if err := os.WriteFile(path, data, 0600); err != nil {
			t.Fatal(err)
		}
	}
	cmd := exec.Command("clang", "-std=c11", "-Wall", "-Wextra", "-Werror", "-pthread", "-include", seamPath, programPath, runtimePath, "-o", executable)
	if output, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("compile fs.read_file harness: %v\n%s", err, output)
	}
	if output, err := exec.Command(executable).CombinedOutput(); err != nil {
		t.Fatalf("fs.read_file harness: %v output=%q", err, output)
	}
}

func TestRuntimeFSWriteFileSyscallContract(t *testing.T) {
	if runtime.GOOS != "linux" || runtime.GOARCH != "amd64" {
		t.Skip("runtime integration tests currently target Linux x86-64")
	}
	if _, err := exec.LookPath("clang"); err != nil {
		t.Skip("clang is unavailable")
	}
	dir := t.TempDir()
	seam := `int vexrt_test_fs_open(const char *, int, ...);
int vexrt_test_fs_fstat(int, void *);
int vexrt_test_fs_ftruncate(int, long long);
long vexrt_test_fs_write(int, const void *, unsigned long);
int vexrt_test_fs_close(int);
#define VEXRT_FS_WRITE_OPEN_CALL vexrt_test_fs_open
#define VEXRT_FS_FSTAT_CALL vexrt_test_fs_fstat
#define VEXRT_FS_WRITE_FTRUNCATE_CALL vexrt_test_fs_ftruncate
#define VEXRT_FS_WRITE_CALL vexrt_test_fs_write
#define VEXRT_FS_CLOSE_CALL vexrt_test_fs_close
`
	seamPath := filepath.Join(dir, "seam.h")
	if err := os.WriteFile(seamPath, []byte(seam), 0600); err != nil {
		t.Fatal(err)
	}
	program := `#define _GNU_SOURCE
#include <sys/types.h>
#include "runtime.h"
#include <errno.h>
#include <fcntl.h>
#include <limits.h>
#include <stdarg.h>
#include <stdint.h>
#include <string.h>
#include <sys/stat.h>

static const unsigned char expected_path[] = {'f', 0xff, 'x'};
static const unsigned char expected_data[] = {0xff, 0x00, 0x41, 0x80};
static const unsigned char data[] = {0x91, 0xff, 0x00, 0x41, 0x80, 0x92};
static const unsigned char path_data[] = {0x91, 'f', 0xff, 'x', 0x92};
static unsigned char written[32];
static size_t written_len, action_at, write_calls, open_calls, stat_calls, truncate_calls, close_calls;
static const char *actions;
static int open_error, stat_error, truncate_error, close_error, non_regular, empty_path, open_interrupts, stat_interrupts, truncate_interrupts;
static int sequence, stat_order, truncate_order, write_order;

int vexrt_test_fs_open(const char *path, int flags, ...) {
    ++open_calls; ++sequence;
    if (open_interrupts != 0) { --open_interrupts; errno = EINTR; return -1; }
    va_list arguments; va_start(arguments, flags); unsigned int mode = va_arg(arguments, unsigned int); va_end(arguments);
    if ((flags & O_ACCMODE) != O_WRONLY || (flags & (O_CREAT | O_CLOEXEC | O_NONBLOCK)) != (O_CREAT | O_CLOEXEC | O_NONBLOCK) || (flags & O_TRUNC) != 0 || mode != 0666) { errno = EINVAL; return -1; }
    if (empty_path) { if (path[0] != 0) { errno = EINVAL; return -1; } errno = ENOENT; return -1; }
    if (strlen(path) != sizeof(expected_path) || memcmp(path, expected_path, sizeof(expected_path)) != 0) { errno = EINVAL; return -1; }
    if (open_error != 0) { errno = open_error; return -1; }
    return 23;
}

int vexrt_test_fs_fstat(int fd, void *opaque) {
    ++stat_calls; stat_order = ++sequence;
    if (fd != 23) { errno = EBADF; return -1; }
    if (stat_interrupts != 0) { --stat_interrupts; errno = EINTR; return -1; }
    if (stat_error != 0) { errno = stat_error; return -1; }
    struct stat *metadata = (struct stat *)opaque;
    memset(metadata, 0, sizeof(*metadata));
    metadata->st_mode = non_regular ? S_IFIFO : S_IFREG;
    return 0;
}

int vexrt_test_fs_ftruncate(int fd, long long length) {
    ++truncate_calls; truncate_order = ++sequence;
    if (fd != 23 || length != 0) { errno = EINVAL; return -1; }
    if (truncate_interrupts != 0) { --truncate_interrupts; errno = EINTR; return -1; }
    if (truncate_error != 0) { errno = truncate_error; return -1; }
    return 0;
}

long vexrt_test_fs_write(int fd, const void *buffer, size_t count) {
    ++write_calls; if (write_order == 0) write_order = ++sequence;
    if (fd != 23) { errno = EBADF; return -1; }
    char action = actions[action_at];
    if (action == 0) return 0;
    ++action_at;
    if (action == 'e') { errno = EINTR; return -1; }
    if (action == 'r') { errno = EACCES; return -1; }
    size_t amount = (size_t)(action - '0');
    if (amount > count) amount = count;
    if (amount > sizeof(data) - written_len) amount = sizeof(data) - written_len;
    memcpy(written + written_len, buffer, amount); written_len += amount;
    return (long)amount;
}

int vexrt_test_fs_close(int fd) {
    ++close_calls;
    if (fd != 23) { errno = EBADF; return -1; }
    if (close_error != 0) { errno = close_error; return -1; }
    return 0;
}

static void reset(const char *next_actions) {
    actions = next_actions; action_at = written_len = write_calls = open_calls = stat_calls = truncate_calls = close_calls = 0;
    open_error = stat_error = truncate_error = close_error = non_regular = empty_path = open_interrupts = stat_interrupts = truncate_interrupts = 0;
    sequence = stat_order = truncate_order = write_order = 0;
    memset(written, 0, sizeof(written));
}

int main(void) {
    vexrt_init(5);
    reset("e22"); open_interrupts = stat_interrupts = truncate_interrupts = 1;
    if (vexrt_fs_write_file(path_data, 1, 3, data, 1, sizeof(expected_data)) != 0) return 10;
    if (written_len != sizeof(expected_data) || memcmp(written, expected_data, sizeof(expected_data)) != 0 || write_calls != 3 || close_calls != 1 || open_calls != 2 || stat_calls != 2 || truncate_calls != 2) return 11;
    if (!(stat_order < truncate_order && truncate_order < write_order)) return 12;

    reset(""); truncate_interrupts = 1;
    if (vexrt_fs_write_file(path_data, 1, 3, NULL, 0, 0) != 0 || truncate_calls != 2 || write_calls != 0 || close_calls != 1) return 13;

    reset(""); non_regular = 1;
    if (vexrt_fs_write_file(path_data, 1, 3, data, 0, sizeof(data)) != EINVAL || truncate_calls != 0 || write_calls != 0 || close_calls != 1) return 14;

    reset(""); stat_error = EACCES; close_error = EIO;
    if (vexrt_fs_write_file(path_data, 1, 3, data, 0, sizeof(data)) != EACCES || truncate_calls != 0 || write_calls != 0 || close_calls != 1) return 25;

    reset(""); truncate_error = EROFS; close_error = EIO;
    if (vexrt_fs_write_file(path_data, 1, 3, data, 0, sizeof(data)) != EROFS || write_calls != 0 || close_calls != 1) return 15;

    reset("0");
    if (vexrt_fs_write_file(path_data, 1, 3, data, 0, sizeof(data)) != EIO || close_calls != 1) return 16;

    reset("r"); close_error = EIO;
    if (vexrt_fs_write_file(path_data, 1, 3, data, 0, sizeof(data)) != EACCES || close_calls != 1) return 17;

    reset("4"); close_error = EIO;
    if (vexrt_fs_write_file(path_data, 1, 3, data, 1, sizeof(expected_data)) != EIO || written_len != sizeof(expected_data) || close_calls != 1) return 18;

    reset(""); close_error = EIO;
    if (vexrt_fs_write_file(path_data, 1, 3, NULL, 0, 0) != EIO || truncate_calls != 1 || write_calls != 0 || close_calls != 1) return 26;

    reset(""); open_error = ENOENT;
    if (vexrt_fs_write_file(path_data, 1, 3, data, 0, sizeof(data)) != ENOENT || stat_calls != 0 || close_calls != 0) return 19;

    reset(""); empty_path = 1;
    if (vexrt_fs_write_file(NULL, 0, 0, data, 0, sizeof(data)) != ENOENT || open_calls != 1 || stat_calls != 0 || close_calls != 0) return 27;

    reset("");
    const unsigned char nul_path[] = {'a', 0, 'b'};
    if (vexrt_fs_write_file(nul_path, 0, sizeof(nul_path), data, 0, sizeof(data)) != EINVAL || open_calls != 0) return 20;
    unsigned char long_path[PATH_MAX] = {0};
    if (vexrt_fs_write_file(long_path, 0, sizeof(long_path), data, 0, sizeof(data)) != ENAMETOOLONG || open_calls != 0) return 21;
    if (vexrt_fs_write_file(path_data, SIZE_MAX, 1, data, 0, sizeof(data)) != EINVAL || open_calls != 0) return 22;
    if (vexrt_fs_write_file(path_data, 1, 3, NULL, 0, 1) != EINVAL || open_calls != 0) return 23;
    if (vexrt_fs_write_file(path_data, 1, 3, data, SIZE_MAX, 1) != EINVAL || open_calls != 0) return 24;
    vexrt_shutdown();
    return 0;
}`
	runtimePath := filepath.Join(dir, "runtime.c")
	headerPath := filepath.Join(dir, "runtime.h")
	programPath := filepath.Join(dir, "harness.c")
	executable := filepath.Join(dir, "harness")
	for path, data := range map[string][]byte{runtimePath: Source, headerPath: Header, programPath: []byte(currentRuntimeABI(program))} {
		if err := os.WriteFile(path, data, 0600); err != nil {
			t.Fatal(err)
		}
	}
	cmd := exec.Command("clang", "-std=c11", "-Wall", "-Wextra", "-Werror", "-pthread", "-include", seamPath, programPath, runtimePath, "-o", executable)
	if output, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("compile fs.write_file harness: %v\n%s", err, output)
	}
	if output, err := exec.Command(executable).CombinedOutput(); err != nil {
		t.Fatalf("fs.write_file harness: %v output=%q", err, output)
	}
}

func TestRuntimeFSRemoveFileSyscallContract(t *testing.T) {
	if runtime.GOOS != "linux" || runtime.GOARCH != "amd64" {
		t.Skip("runtime integration tests currently target Linux x86-64")
	}
	if _, err := exec.LookPath("clang"); err != nil {
		t.Skip("clang is unavailable")
	}
	dir := t.TempDir()
	seam := `int vexrt_test_unlink(const char *);
#define VEXRT_FS_UNLINK_CALL vexrt_test_unlink
`
	seamPath := filepath.Join(dir, "seam.h")
	if err := os.WriteFile(seamPath, []byte(seam), 0600); err != nil {
		t.Fatal(err)
	}
	program := `#define _GNU_SOURCE
#include "runtime.h"
#include <errno.h>
#include <limits.h>
#include <stdint.h>
#include <string.h>

static int unlink_calls, interrupts, unlink_error, no_errno;
static const unsigned char path_data[] = {0x91, 'f', 0xff, 'x', 0x92};
static const unsigned char expected_path[] = {'f', 0xff, 'x'};
static char observed_path[8];
int vexrt_test_unlink(const char *path) {
    ++unlink_calls;
    strncpy(observed_path, path, sizeof(observed_path) - 1);
    if (interrupts > 0) { --interrupts; errno = EINTR; return -1; }
    if (unlink_error != 0) { errno = unlink_error; return -1; }
    if (no_errno) { errno = 0; return -1; }
    return 0;
}
static void reset(void) { unlink_calls = interrupts = unlink_error = no_errno = 0; memset(observed_path, 0, sizeof(observed_path)); }
int main(void) {
    vexrt_init(5);
    reset(); interrupts = 1;
    if (vexrt_fs_remove_file(path_data, 1, 3) != EINTR || unlink_calls != 1) return 10;
    if (strlen(observed_path) != sizeof(expected_path) || memcmp(observed_path, expected_path, sizeof(expected_path)) != 0) return 11;
    reset(); unlink_error = ENOENT;
    if (vexrt_fs_remove_file(path_data, 1, 3) != ENOENT || unlink_calls != 1) return 12;
    reset(); unlink_error = ENOENT;
    if (vexrt_fs_remove_file(path_data, 0, 0) != ENOENT || unlink_calls != 1 || observed_path[0] != '\0') return 18;
    reset(); no_errno = 1;
    if (vexrt_fs_remove_file(path_data, 1, 3) != EIO || unlink_calls != 1) return 13;
    reset();
    const unsigned char nul_path[] = {'a', 0, 'b'};
    if (vexrt_fs_remove_file(nul_path, 0, sizeof(nul_path)) != EINVAL || unlink_calls != 0) return 14;
    unsigned char long_path[PATH_MAX] = {0};
    if (vexrt_fs_remove_file(long_path, 0, sizeof(long_path)) != ENAMETOOLONG || unlink_calls != 0) return 15;
    if (vexrt_fs_remove_file(path_data, SIZE_MAX, 1) != EINVAL || unlink_calls != 0) return 16;
    if (vexrt_fs_remove_file(NULL, 0, 1) != EINVAL || unlink_calls != 0) return 17;
    vexrt_shutdown();
    return 0;
}`
	runtimePath := filepath.Join(dir, "runtime.c")
	headerPath := filepath.Join(dir, "runtime.h")
	programPath := filepath.Join(dir, "harness.c")
	executable := filepath.Join(dir, "harness")
	for path, data := range map[string][]byte{runtimePath: Source, headerPath: Header, programPath: []byte(currentRuntimeABI(program))} {
		if err := os.WriteFile(path, data, 0600); err != nil {
			t.Fatal(err)
		}
	}
	cmd := exec.Command("clang", "-std=c11", "-Wall", "-Wextra", "-Werror", "-pthread", "-include", seamPath, programPath, runtimePath, "-o", executable)
	if output, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("compile fs.remove_file harness: %v\n%s", err, output)
	}
	if output, err := exec.Command(executable).CombinedOutput(); err != nil {
		t.Fatalf("fs.remove_file harness: %v output=%q", err, output)
	}
}

func TestRuntimeCryptoRandomBytesSyscallBehavior(t *testing.T) {
	if runtime.GOOS != "linux" || runtime.GOARCH != "amd64" {
		t.Skip("runtime integration tests currently target Linux x86-64")
	}
	for _, test := range []struct {
		name, actions, wantData      string
		capacity, wantErr, wantCalls int
		nullBuffer                   bool
	}{
		{"short reads and EINTR", "e3", "AAABBB", 6, 0, 3, false},
		{"zero capacity", "", "", 0, 0, 0, false},
		{"system error", "r", "", 6, 13, 1, false},
		{"error without errno", "z", "", 6, 5, 1, false},
		{"zero progress", "0", "", 6, 5, 1, false},
		{"null nonempty buffer", "", "", 1, 22, 0, true},
	} {
		t.Run(test.name, func(t *testing.T) {
			dir := t.TempDir()
			seam := `long vexrt_test_getrandom(void *, unsigned long, unsigned int);
#define VEXRT_GETRANDOM_CALL vexrt_test_getrandom
`
			if err := os.WriteFile(filepath.Join(dir, "seam.h"), []byte(seam), 0600); err != nil {
				t.Fatal(err)
			}
			buffer := "buffer"
			if test.nullBuffer {
				buffer = "NULL"
			}
			program := `#include <sys/types.h>
#include "runtime.h"
#include <errno.h>
#include <string.h>
static const char *actions = "` + test.actions + `";
static size_t action_at, calls, output_at;
ssize_t vexrt_test_getrandom(void *buffer, size_t count, unsigned int flags) {
    (void)flags; ++calls;
    char action = actions[action_at++];
    if (action == 'e') { errno = EINTR; return -1; }
    if (action == 'r') { errno = EACCES; return -1; }
    if (action == 'z') { errno = 0; return -1; }
    if (action == '0') return 0;
    size_t amount = (size_t)(action - '0'); if (amount > count) amount = count;
    memset((unsigned char *)buffer, output_at == 0 ? 'A' : 'B', amount);
    output_at += amount; return (ssize_t)amount;
}
int main(void) {
    vexrt_init(5);
    unsigned char buffer[16] = {0};
    int32_t result = vexrt_crypto_random_bytes(` + buffer + `, ` + fmt.Sprint(test.capacity) + `);
    if (result != ` + fmt.Sprint(test.wantErr) + `) return 10;
    if (calls != ` + fmt.Sprint(test.wantCalls) + `) return 11;
    if (memcmp(buffer, "` + test.wantData + `", ` + fmt.Sprint(len(test.wantData)) + `) != 0) return 12;
    vexrt_shutdown(); return 0;
}`
			runtimePath := filepath.Join(dir, "runtime.c")
			headerPath := filepath.Join(dir, "runtime.h")
			programPath := filepath.Join(dir, "harness.c")
			executable := filepath.Join(dir, "harness")
			for path, data := range map[string][]byte{runtimePath: Source, headerPath: Header, programPath: []byte(currentRuntimeABI(program))} {
				if err := os.WriteFile(path, data, 0600); err != nil {
					t.Fatal(err)
				}
			}
			cmd := exec.Command("clang", "-std=c11", "-Wall", "-Wextra", "-Werror", "-pthread", "-include", filepath.Join(dir, "seam.h"), programPath, runtimePath, "-o", executable)
			if output, err := cmd.CombinedOutput(); err != nil {
				t.Fatalf("compile getrandom-seam harness: %v\n%s", err, output)
			}
			if output, err := exec.Command(executable).CombinedOutput(); err != nil {
				t.Fatalf("random_bytes harness: %v output=%q", err, output)
			}
		})
	}
}

func TestRuntimeCryptoRandomBytesUsesOSGenerator(t *testing.T) {
	program := `#include "runtime.h"
int main(void) {
    vexrt_init(5);
    unsigned char buffer[32];
    if (vexrt_crypto_random_bytes(buffer, sizeof(buffer)) != 0) return 1;
    if (vexrt_crypto_random_bytes(NULL, 0) != 0) return 2;
    vexrt_shutdown(); return 0;
}`
	executable := compileHarness(t, program)
	if output, err := exec.Command(executable).CombinedOutput(); err != nil {
		t.Fatalf("OS random_bytes harness: %v output=%q", err, output)
	}
}

func TestRuntimeRejectsForeignThreadBeforeAccess(t *testing.T) {
	for name, operation := range map[string]string{
		"poll":                    "vexrt_poll();",
		"shutdown":                "vexrt_shutdown();",
		"panic":                   "vexrt_panic(1);",
		"assert failure":          "vexrt_assert_fail();",
		"entry error":             "VexString message = {NULL, 0}; vexrt_report_error(&message);",
		"monotonic clock":         "(void)vexrt_time_monotonic_ns();",
		"argument count":          "(void)vexrt_os_argument_count();",
		"argument lookup":         "VexString output; (void)vexrt_os_argument(0, &output);",
		"wall clock":              "(void)vexrt_time_wall_ns();",
		"sleep":                   "(void)vexrt_time_sleep_ns(0);",
		"random bytes":            "unsigned char byte = 0; (void)vexrt_crypto_random_bytes(&byte, 1);",
		"allocation":              "vexrt_alloc_bytes(1);",
		"descriptor allocation":   "VexDescriptor descriptor = {0, 0, NULL, 0, 0, NULL}; (void)vexrt_alloc(&descriptor);",
		"collection":              "vexrt_collect();",
		"root push":               "VexRoot root; void *slot = NULL; vexrt_root_push(&root, &slot);",
		"root pop":                "VexRoot root; void *slot = NULL; vexrt_root_push(&root, &slot); vexrt_root_pop(&root);",
		"defer registration":      "VexDeferEntry *head = NULL; vexrt_defer_push(&head, NULL, noop_defer);",
		"defer execution":         "VexDeferEntry *head = NULL; vexrt_defer_run(&head);",
		"heap counter":            "(void)vexrt_heap_bytes();",
		"live object counter":     "(void)vexrt_live_objects();",
		"collection counter":      "(void)vexrt_collection_count();",
		"nonallocating formatter": "VexString out; vexrt_string_format_bool(1, &out);",
		"character formatter":     "VexString out; vexrt_string_format_char('x', &out);",
		"integer formatter":       "VexString out; vexrt_string_format_i128(1, 32, 1, &out);",
		"float formatter":         "VexString out; vexrt_string_format_f64(1.0, 0, &out);",
		"string concatenation":    "VexString a = {NULL, 0}, b = {NULL, 0}, out; vexrt_string_concat(&a, &b, &out);",
	} {
		t.Run(name, func(t *testing.T) {
			program := `#include "runtime.h"
#include <pthread.h>
void noop_defer(void *unused) { (void)unused; }
static void *foreign(void *unused) { (void)unused; ` + operation + ` return NULL; }
int main(void) {
    vexrt_init(5);
    pthread_t thread;
    if (pthread_create(&thread, NULL, foreign, NULL) != 0) return 2;
    (void)pthread_join(thread, NULL);
    vexrt_shutdown();
    return 0;
}`
			executable := compileHarnessWithFlags(t, program, "-pthread")
			output, err := exec.Command(executable).CombinedOutput()
			exit, ok := err.(*exec.ExitError)
			if !ok || exit.ExitCode() != 70 || !strings.Contains(string(output), "runtime operation from unregistered thread") {
				t.Fatalf("foreign thread %s result: exit=%v output=%q err=%v", name, exit, output, err)
			}
		})
	}
}

func TestRuntimeRegisteredMutatorRootsAcrossStopTheWorldCollection(t *testing.T) {
	program := `#include "runtime.h"
#include <pthread.h>
#include <sched.h>
#include <stdatomic.h>
static _Atomic int ready, finish;
static void *worker(void *unused) {
    (void)unused;
    vexrt_mutator_attach();
    void *object = vexrt_alloc_bytes(16);
    VexRoot root;
    vexrt_root_push(&root, &object);
    atomic_store_explicit(&ready, 1, memory_order_release);
    while (!atomic_load_explicit(&finish, memory_order_acquire)) vexrt_poll();
    vexrt_root_pop(&root);
    vexrt_mutator_detach();
    return NULL;
}
int main(void) {
    vexrt_init(5);
    pthread_t thread;
    if (pthread_create(&thread, NULL, worker, NULL) != 0) return 1;
    while (!atomic_load_explicit(&ready, memory_order_acquire)) sched_yield();
    vexrt_collect();
    if (vexrt_live_objects() != 1) return 2;
    atomic_store_explicit(&finish, 1, memory_order_release);
    if (pthread_join(thread, NULL) != 0) return 3;
    vexrt_collect();
    if (vexrt_live_objects() != 0) return 4;
    vexrt_shutdown();
    return 0;
}`
	executable := compileHarness(t, program)
	if output, err := exec.Command(executable).CombinedOutput(); err != nil {
		t.Fatalf("registered mutator collection: %v output=%q", err, output)
	}
}

func TestRuntimeGCScansMutatorBlockedInSleep(t *testing.T) {
	program := `#include "runtime.h"
#include <pthread.h>
#include <sched.h>
#include <stdatomic.h>
#include <time.h>
static _Atomic int ready, finished;
static void *worker(void *unused) {
    (void)unused;
    vexrt_mutator_attach();
    void *object = vexrt_alloc_bytes(16);
    VexRoot root;
    vexrt_root_push(&root, &object);
    atomic_store_explicit(&ready, 1, memory_order_release);
    (void)vexrt_time_sleep_ns(UINT64_C(300000000));
    atomic_store_explicit(&finished, 1, memory_order_release);
    vexrt_root_pop(&root);
    vexrt_mutator_detach();
    return NULL;
}
int main(void) {
    vexrt_init(5);
    pthread_t thread;
    if (pthread_create(&thread, NULL, worker, NULL) != 0) return 1;
    while (!atomic_load_explicit(&ready, memory_order_acquire)) sched_yield();
    struct timespec wait = {0, 20000000};
    nanosleep(&wait, NULL);
    if (atomic_load_explicit(&finished, memory_order_acquire)) return 2;
    vexrt_collect();
    if (vexrt_live_objects() != 1) return 3;
    if (atomic_load_explicit(&finished, memory_order_acquire)) return 4;
    if (pthread_join(thread, NULL) != 0) return 5;
    vexrt_collect();
    if (vexrt_live_objects() != 0) return 6;
    vexrt_shutdown();
    return 0;
}`
	executable := compileHarness(t, program)
	if output, err := exec.Command(executable).CombinedOutput(); err != nil {
		t.Fatalf("blocked mutator collection: %v output=%q", err, output)
	}
}

func TestRuntimeGCScansMutatorBlockedInRead(t *testing.T) {
	if runtime.GOOS != "linux" || runtime.GOARCH != "amd64" {
		t.Skip("runtime integration tests currently target Linux x86-64")
	}
	dir := t.TempDir()
	seam := `long vexrt_test_blocking_read(int, void *, unsigned long);
#define VEXRT_READ_CALL vexrt_test_blocking_read
`
	seamPath := filepath.Join(dir, "read-seam.h")
	if err := os.WriteFile(seamPath, []byte(seam), 0600); err != nil {
		t.Fatal(err)
	}
	program := `#include "runtime.h"
#include <pthread.h>
#include <sched.h>
#include <stdatomic.h>
#include <sys/types.h>
#include <unistd.h>
static _Atomic int read_entered, failures;
ssize_t vexrt_test_blocking_read(int fd, void *buffer, size_t capacity) {
    atomic_store_explicit(&read_entered, 1, memory_order_release);
    return read(fd, buffer, capacity);
}
static void *worker(void *unused) {
    (void)unused;
    vexrt_mutator_attach();
    void *object = vexrt_alloc_bytes(16);
    VexRoot root;
    vexrt_root_push(&root, &object);
    unsigned char byte = 0;
    int64_t result = vexrt_io_read_some(&byte, 1);
    if (result != 1 || byte != 'x') atomic_store(&failures, 1);
    vexrt_root_pop(&root);
    vexrt_mutator_detach();
    return NULL;
}
int main(void) {
    vexrt_init(5);
    int pipe_fds[2];
    if (pipe(pipe_fds) != 0 || dup2(pipe_fds[0], STDIN_FILENO) < 0) return 1;
    close(pipe_fds[0]);
    pthread_t thread;
    if (pthread_create(&thread, NULL, worker, NULL) != 0) return 2;
    while (!atomic_load_explicit(&read_entered, memory_order_acquire)) sched_yield();
    vexrt_collect();
    if (vexrt_live_objects() != 1) return 3;
    if (write(pipe_fds[1], "x", 1) != 1) return 4;
    close(pipe_fds[1]);
    if (pthread_join(thread, NULL) != 0) return 5;
    if (atomic_load(&failures)) return 6;
    vexrt_collect();
    if (vexrt_live_objects() != 0) return 7;
    vexrt_shutdown();
    return 0;
}`
	executable := compileHarnessWithFlags(t, program, "-pthread", "-include", seamPath)
	if output, err := exec.Command(executable).CombinedOutput(); err != nil {
		t.Fatalf("blocked-read collection: %v output=%q", err, output)
	}
}

func TestRuntimeConcurrentRegisteredMutatorsAllocateAndCollect(t *testing.T) {
	program := `#include "runtime.h"
#include <pthread.h>
#include <sched.h>
#include <stdatomic.h>
static _Atomic int active = 2, failures;
static void *worker(void *unused) {
    (void)unused;
    vexrt_mutator_attach();
    for (int index = 0; index < 100; ++index) {
        void *object = vexrt_alloc_bytes(32);
        VexRoot root;
        vexrt_root_push(&root, &object);
        vexrt_collect();
        if (vexrt_live_objects() == 0) atomic_fetch_add_explicit(&failures, 1, memory_order_relaxed);
        vexrt_root_pop(&root);
        vexrt_poll();
    }
    vexrt_mutator_detach();
    atomic_fetch_sub_explicit(&active, 1, memory_order_release);
    return NULL;
}
int main(void) {
    vexrt_init(5);
    pthread_t first, second;
    if (pthread_create(&first, NULL, worker, NULL) != 0) return 1;
    if (pthread_create(&second, NULL, worker, NULL) != 0) return 2;
    while (atomic_load_explicit(&active, memory_order_acquire) != 0) {
        vexrt_collect();
        sched_yield();
    }
    if (pthread_join(first, NULL) != 0 || pthread_join(second, NULL) != 0) return 3;
    vexrt_collect();
    if (atomic_load_explicit(&failures, memory_order_relaxed) != 0 || vexrt_live_objects() != 0) return 4;
    vexrt_shutdown();
    return 0;
}`
	executable := compileHarness(t, program)
	if output, err := exec.Command(executable).CombinedOutput(); err != nil {
		t.Fatalf("concurrent allocation/collection: %v output=%q", err, output)
	}
	if threadSanitizerAvailable(t) {
		sanitized := compileHarnessWithFlags(t, program, "-pthread", "-fsanitize=thread")
		cmd := exec.Command(sanitized)
		cmd.Env = append(os.Environ(), "TSAN_OPTIONS=halt_on_error=1")
		if output, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("ThreadSanitizer reported a runtime race: %v output=%q", err, output)
		}
	}
}

func threadSanitizerAvailable(t *testing.T) bool {
	t.Helper()
	if runtime.GOOS != "linux" || runtime.GOARCH != "amd64" {
		return false
	}
	clang, err := exec.LookPath("clang")
	if err != nil {
		return false
	}
	dir := t.TempDir()
	source := filepath.Join(dir, "probe.c")
	executable := filepath.Join(dir, "probe")
	if err := os.WriteFile(source, []byte("int main(void) { return 0; }\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if output, err := exec.Command(clang, "-fsanitize=thread", source, "-o", executable).CombinedOutput(); err != nil {
		t.Logf("skipping optional C ThreadSanitizer run: %v: %s", err, output)
		return false
	}
	cmd := exec.Command(executable)
	cmd.Env = append(os.Environ(), "TSAN_OPTIONS=halt_on_error=1")
	if output, err := cmd.CombinedOutput(); err != nil {
		t.Logf("skipping optional C ThreadSanitizer run: %v: %s", err, output)
		return false
	}
	return true
}

func TestRuntimeShutdownRejectsAttachedMutators(t *testing.T) {
	program := `#include "runtime.h"
#include <pthread.h>
#include <sched.h>
#include <stdatomic.h>
static _Atomic int attached;
static void *worker(void *unused) {
    (void)unused;
    vexrt_mutator_attach();
    atomic_store_explicit(&attached, 1, memory_order_release);
    for (;;) vexrt_poll();
}
int main(void) {
    vexrt_init(5);
    pthread_t thread;
    if (pthread_create(&thread, NULL, worker, NULL) != 0) return 2;
    while (!atomic_load_explicit(&attached, memory_order_acquire)) sched_yield();
    vexrt_shutdown();
    return 0;
}`
	executable := compileHarness(t, program)
	output, err := exec.Command(executable).CombinedOutput()
	exit, ok := err.(*exec.ExitError)
	if !ok || exit.ExitCode() != 70 || !strings.Contains(string(output), "runtime shutdown with attached mutators") {
		t.Fatalf("shutdown with attached mutator: exit=%v output=%q err=%v", exit, output, err)
	}
}

func TestRuntimeSleepUsesNanosecondsAndResumesAfterSignal(t *testing.T) {
	program := `#include "runtime.h"
#include <signal.h>
#include <sys/time.h>
static void interrupt_sleep(int unused) { (void)unused; }
int main(void) {
    vexrt_init(5);
    struct sigaction action = {0};
    action.sa_handler = interrupt_sleep;
    sigemptyset(&action.sa_mask);
    if (sigaction(SIGALRM, &action, NULL) != 0) return 1;
    struct itimerval timer = {{0, 1000}, {0, 1000}};
    if (setitimer(ITIMER_REAL, &timer, NULL) != 0) return 2;
    int64_t start = vexrt_time_monotonic_ns();
    if (vexrt_time_sleep_ns(UINT64_C(10000000)) != 0) return 3;
    int64_t elapsed = vexrt_time_monotonic_ns() - start;
    if (elapsed < INT64_C(9000000)) return 4;
    if (vexrt_time_sleep_ns(0) != 0) return 5;
    vexrt_shutdown();
    return 0;
}`
	executable := compileHarness(t, program)
	if output, err := exec.Command(executable).CombinedOutput(); err != nil {
		t.Fatalf("runtime sleep contract failed: %v\n%s", err, output)
	}
}

func TestRuntimeInitializationHasOneAtomicOwner(t *testing.T) {
	program := `#include "runtime.h"
#include <pthread.h>
static void *initialize(void *unused) { (void)unused; vexrt_init(5); return NULL; }
int main(void) {
    pthread_t first, second;
    if (pthread_create(&first, NULL, initialize, NULL) != 0) return 2;
    if (pthread_create(&second, NULL, initialize, NULL) != 0) return 3;
    (void)pthread_join(first, NULL);
    (void)pthread_join(second, NULL);
    return 0;
}`
	executable := compileHarnessWithFlags(t, program, "-pthread")
	output, err := exec.Command(executable).CombinedOutput()
	exit, ok := err.(*exec.ExitError)
	if !ok || exit.ExitCode() != 70 || !strings.Contains(string(output), "runtime initialized more than once") {
		t.Fatalf("concurrent initialization result: exit=%v output=%q err=%v", exit, output, err)
	}
}

func TestRuntimeLifecycleAndABIVersion(t *testing.T) {
	executable := compileHarness(t, "#include \"runtime.h\"\nint main(void) { vexrt_init(5); vexrt_poll(); vexrt_poll(); vexrt_shutdown(); return 0; }")
	if output, err := exec.Command(executable).CombinedOutput(); err != nil {
		t.Fatalf("runtime lifecycle failed: %v\n%s", err, output)
	}

	executable = compileHarness(t, "#include \"runtime.h\"\nint main(void) { vexrt_init(99); return 0; }")
	output, err := exec.Command(executable).CombinedOutput()
	exit, ok := err.(*exec.ExitError)
	if !ok || exit.ExitCode() != 70 || !strings.Contains(string(output), "runtime ABI mismatch") {
		t.Fatalf("ABI mismatch result: exit=%v output=%q err=%v", exit, output, err)
	}
}

func TestRuntimeClocksUseNanosecondsAndMonotonicDoesNotRegress(t *testing.T) {
	program := `#include "runtime.h"
#include <time.h>
int main(void) {
    vexrt_init(5);
    int64_t previous = vexrt_time_monotonic_ns();
    if (previous <= 0) return 1;
    for (int i = 0; i < 10000; ++i) {
        int64_t current = vexrt_time_monotonic_ns();
        if (current < previous) return 2;
        previous = current;
    }
    int64_t wall = vexrt_time_wall_ns();
    int64_t epoch = (int64_t)time(NULL);
    int64_t reported_epoch = wall / INT64_C(1000000000);
    if (reported_epoch - epoch < -2 || reported_epoch - epoch > 2) return 3;
    vexrt_shutdown();
    return 0;
}`
	executable := compileHarness(t, program)
	if output, err := exec.Command(executable).CombinedOutput(); err != nil {
		t.Fatalf("runtime clock contract failed: %v\n%s", err, output)
	}
}

func TestRuntimeStringFormattingAndConcatenation(t *testing.T) {
	program := `#include "runtime.h"
#include <string.h>
static int eq(VexString s, const char *text) { size_t n = strlen(text); return s.len == n && memcmp(s.data, text, n) == 0; }
int main(void) {
    vexrt_init(5);
    VexString a, b, c;
    vexrt_string_format_i128(-123456789, 32, 1, &a);
    vexrt_string_format_bool(1, &b);
    if (!eq(a, "-123456789") || !eq(b, "true")) return 1;
    vexrt_string_concat(&a, &b, &c);
    if (!eq(c, "-123456789true")) return 2;
    vexrt_string_format_char(0x1f642, &a);
    if (a.len != 4 || a.data[0] != 0xf0) return 3;
    vexrt_string_format_f64(0.5, 0, &a);
    if (!eq(a, "0.5")) return 4;
    vexrt_shutdown();
    return 0;
}`
	executable := compileHarness(t, program)
	if output, err := exec.Command(executable).CombinedOutput(); err != nil {
		t.Fatalf("runtime string helpers failed: %v\n%s", err, output)
	}
}

func TestRuntimeRejectsPollOutsideInitializedLifetime(t *testing.T) {
	executable := compileHarness(t, "#include \"runtime.h\"\nint main(void) { vexrt_poll(); return 0; }")
	output, err := exec.Command(executable).CombinedOutput()
	exit, ok := err.(*exec.ExitError)
	if !ok || exit.ExitCode() != 70 || !strings.Contains(string(output), "runtime operation outside initialized lifetime") {
		t.Fatalf("poll outside runtime result: exit=%v output=%q err=%v", exit, output, err)
	}
}

func TestRuntimePanicReportsCodeAndUsesExitStatus(t *testing.T) {
	executable := compileHarness(t, "#include \"runtime.h\"\nint main(void) { vexrt_init(5); vexrt_panic(9); }")
	output, err := exec.Command(executable).CombinedOutput()
	exit, ok := err.(*exec.ExitError)
	if !ok || exit.ExitCode() != 101 || !strings.Contains(string(output), "runtime safety check 9 failed") {
		t.Fatalf("panic result: exit=%v output=%q err=%v", exit, output, err)
	}
}

func TestRuntimePanicRunsDefersAcrossFramesInLIFOOrder(t *testing.T) {
	program := `#include "runtime.h"
#include <stdint.h>
#include <stdio.h>
static void record(void *raw) { fprintf(stderr, "defer:%lu\n", (unsigned long)(uintptr_t)raw); }
int main(void) {
    vexrt_init(5);
    VexDeferEntry *outer = NULL;
    VexDeferEntry *inner = NULL;
    vexrt_defer_push(&outer, (void *)(uintptr_t)1, record);
    vexrt_defer_push(&inner, (void *)(uintptr_t)2, record);
    vexrt_panic(9);
}`
	executable := compileHarness(t, program)
	output, err := exec.Command(executable).CombinedOutput()
	exit, ok := err.(*exec.ExitError)
	want := "vex: runtime safety check 9 failed\ndefer:2\ndefer:1\n"
	if !ok || exit.ExitCode() != 101 || string(output) != want {
		t.Fatalf("panic unwind result: exit=%v output=%q err=%v, want status 101 and %q", exit, output, err, want)
	}
}

func TestRuntimePanicUnwindTracesActiveAndRunningDeferPayloads(t *testing.T) {
	program := `#include "runtime.h"
#include <assert.h>
#include <stddef.h>
#include <stdint.h>
#include <stdio.h>
typedef struct Child { uint64_t value; } Child;
typedef struct Payload { Child *child; uint64_t value; } Payload;
static const VexDescriptor child_descriptor = { sizeof(Child), 0, NULL, 0, 0, NULL };
static const size_t payload_pointers[] = { offsetof(Payload, child) };
static const VexDescriptor payload_descriptor = { sizeof(Payload), 1, payload_pointers, 0, 0, NULL };
static void record(void *raw) {
    Payload *payload = raw;
    vexrt_collect();
    assert(payload->child != NULL);
    assert(payload->child->value == payload->value * 10);
    fprintf(stderr, "payload:%lu\n", (unsigned long)payload->value);
}
static void add_defer(VexDeferEntry **head, uint64_t value) {
    Payload *payload = vexrt_alloc(&payload_descriptor);
    payload->value = value;
    vexrt_defer_push(head, payload, record);
    payload->child = vexrt_alloc(&child_descriptor);
    payload->child->value = value * 10;
}
int main(void) {
    vexrt_init(5);
    VexDeferEntry *outer = NULL;
    VexDeferEntry *inner = NULL;
    add_defer(&outer, 1);
    add_defer(&inner, 2);
    vexrt_panic(9);
}`
	executable := compileHarness(t, program)
	output, err := exec.Command(executable).CombinedOutput()
	exit, ok := err.(*exec.ExitError)
	want := "vex: runtime safety check 9 failed\npayload:2\npayload:1\n"
	if !ok || exit.ExitCode() != 101 || string(output) != want {
		t.Fatalf("panic GC unwind result: exit=%v output=%q err=%v, want status 101 and %q", exit, output, err, want)
	}
}

func TestRuntimePanicDuringDeferUnwindIsFatal(t *testing.T) {
	program := `#include "runtime.h"
#include <stdio.h>
static void record(void *raw) { fprintf(stderr, "defer:%s\n", (const char *)raw); }
static void panic_again(void *raw) { (void)raw; vexrt_panic(10); }
int main(void) {
    vexrt_init(5);
    VexDeferEntry *outer = NULL;
    VexDeferEntry *inner = NULL;
    vexrt_defer_push(&outer, "outer", record);
    vexrt_defer_push(&inner, NULL, panic_again);
    vexrt_panic(9);
}`
	executable := compileHarness(t, program)
	output, err := exec.Command(executable).CombinedOutput()
	exit, ok := err.(*exec.ExitError)
	text := string(output)
	if !ok || exit.ExitCode() != 101 || !strings.Contains(text, "runtime safety check 9 failed") ||
		!strings.Contains(text, "runtime safety check 10 failed") || !strings.Contains(text, "panic during deferred cleanup") || strings.Contains(text, "defer:outer") {
		t.Fatalf("secondary panic result: exit=%v output=%q err=%v", exit, output, err)
	}
}

func TestRuntimeAssertionFailureIsDistinctAndReadable(t *testing.T) {
	executable := compileHarness(t, "#include \"runtime.h\"\nint main(void) { vexrt_init(5); vexrt_assert_fail(); }")
	output, err := exec.Command(executable).CombinedOutput()
	exit, ok := err.(*exec.ExitError)
	if !ok || exit.ExitCode() != 101 || !strings.Contains(string(output), "vex: assertion failed") {
		t.Fatalf("assertion result: exit=%v output=%q err=%v", err, output, err)
	}
}

func TestRuntimeMarkSweepAndCyclicRoots(t *testing.T) {
	program := `#include "runtime.h"
#include <assert.h>
#include <stddef.h>
#include <stdint.h>
typedef struct Node { struct Node *next; uint64_t value; } Node;
static const size_t pointer_offsets[] = { offsetof(Node, next) };
static const VexDescriptor node_descriptor = { sizeof(Node), 1, pointer_offsets, 0, 0, NULL };
int main(void) {
    vexrt_init(5);
    Node *head = vexrt_alloc(&node_descriptor);
    assert((uintptr_t)head % _Alignof(max_align_t) == 0);
    VexRoot head_root;
    vexrt_root_push(&head_root, (void **)&head);
    Node *child = vexrt_alloc(&node_descriptor);
    head->next = child;
    child->next = head;
    child->value = 123;
    vexrt_collect();
    assert(vexrt_live_objects() == 2);
    assert(vexrt_heap_bytes() != 0);
    assert(((Node *)head->next)->value == 123);
    vexrt_root_pop(&head_root);
    head = NULL;
    child = NULL;
    vexrt_collect();
    assert(vexrt_live_objects() == 0);
    assert(vexrt_heap_bytes() == 0);
    vexrt_shutdown();
    return 0;
}`
	executable := compileHarness(t, program)
	if output, err := exec.Command(executable).CombinedOutput(); err != nil {
		t.Fatalf("mark-sweep root/cycle test failed: %v\n%s", err, output)
	}
}

func TestRuntimeAllocationRetryOOMAndSizeOverflow(t *testing.T) {
	if runtime.GOOS != "linux" || runtime.GOARCH != "amd64" {
		t.Skip("runtime integration tests currently target Linux x86-64")
	}
	clang, err := exec.LookPath("clang")
	if err != nil {
		t.Skip("clang is unavailable")
	}
	for _, test := range []struct {
		name, body, want string
		status           int
	}{
		{
			name: "collect once and retry allocation",
			body: `
int main(void) {
    vexrt_init(5);
    (void)vexrt_alloc_bytes(1);
    if (vexrt_live_objects() != 1) return 10;
    vexrt_test_failures = 1;
    void *value = vexrt_alloc_bytes(2);
    if (value == NULL) return 11;
    if (vexrt_collection_count() != 1 || vexrt_live_objects() != 1) return 12;
    vexrt_shutdown();
    return 0;
}`,
			status: 0,
		},
		{
			name:   "fatal after retry also fails",
			body:   `int main(void) { vexrt_init(5); vexrt_test_failures = 2; (void)vexrt_alloc_bytes(1); return 0; }`,
			want:   "vex: out of memory allocating managed object\n",
			status: 71,
		},
		{
			name:   "reject allocation size overflow",
			body:   `int main(void) { vexrt_init(5); (void)vexrt_alloc_bytes(SIZE_MAX); return 0; }`,
			want:   "vex: managed allocation size overflow\n",
			status: 71,
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			dir := t.TempDir()
			seam := `#include <stddef.h>
void *vexrt_test_calloc(size_t, size_t);
#define calloc vexrt_test_calloc
`
			if err := os.WriteFile(filepath.Join(dir, "seam.h"), []byte(seam), 0600); err != nil {
				t.Fatal(err)
			}
			program := `#include "runtime.h"
#include <stdint.h>
#include <stdlib.h>
#include <string.h>
size_t vexrt_test_failures;
void *vexrt_test_calloc(size_t count, size_t size) {
    if (vexrt_test_failures != 0) { --vexrt_test_failures; return NULL; }
    if (size != 0 && count > SIZE_MAX / size) return NULL;
    size_t total = count * size;
    void *memory = malloc(total);
    if (memory != NULL) memset(memory, 0, total);
    return memory;
}
` + test.body
			runtimePath := filepath.Join(dir, "runtime.c")
			headerPath := filepath.Join(dir, "runtime.h")
			programPath := filepath.Join(dir, "harness.c")
			executable := filepath.Join(dir, "harness")
			for path, data := range map[string][]byte{runtimePath: Source, headerPath: Header, programPath: []byte(currentRuntimeABI(program))} {
				if err := os.WriteFile(path, data, 0600); err != nil {
					t.Fatal(err)
				}
			}
			cmd := exec.Command(clang, "-std=c11", "-Wall", "-Wextra", "-Werror", "-include", filepath.Join(dir, "seam.h"), programPath, runtimePath, "-o", executable)
			if output, err := cmd.CombinedOutput(); err != nil {
				t.Fatalf("compile allocation-failure harness: %v\n%s", err, output)
			}
			output, runErr := exec.Command(executable).CombinedOutput()
			if test.status == 0 {
				if runErr != nil || len(output) != 0 {
					t.Fatalf("allocation retry failed: err=%v output=%q", runErr, output)
				}
				return
			}
			exit, ok := runErr.(*exec.ExitError)
			if !ok || exit.ExitCode() != test.status || string(output) != test.want {
				t.Fatalf("allocation failure result: exit=%v output=%q err=%v, want status %d and %q", exit, output, runErr, test.status, test.want)
			}
		})
	}
}

func TestRuntimeDeferStackRunsLIFOAndRootsPayloads(t *testing.T) {
	program := `#include "runtime.h"
#include <assert.h>
#include <stddef.h>
#include <stdint.h>
typedef struct Child { uint64_t value; } Child;
typedef struct Payload { Child *child; uint64_t value; } Payload;
static const VexDescriptor child_descriptor = { sizeof(Child), 0, NULL, 0, 0, NULL };
static const size_t payload_pointers[] = { offsetof(Payload, child) };
static const VexDescriptor payload_descriptor = { sizeof(Payload), 1, payload_pointers, 0, 0, NULL };
static uint64_t order[3];
static size_t calls;
static void record(void *raw) {
    Payload *payload = raw;
    assert(payload != NULL);
    vexrt_collect();
    assert(payload->child != NULL);
    assert(payload->child->value == payload->value * 10);
    order[calls++] = payload->value;
}
int main(void) {
    vexrt_init(5);
    VexDeferEntry *head = NULL;
    for (uint64_t i = 1; i <= 3; ++i) {
        Payload *payload = vexrt_alloc(&payload_descriptor);
        payload->value = i;
        vexrt_defer_push(&head, payload, record);
        payload->child = vexrt_alloc(&child_descriptor);
        payload->child->value = i * 10;
    }
    assert(vexrt_live_objects() == 6);
    vexrt_defer_run(&head);
    assert(head == NULL);
    assert(calls == 3);
    assert(order[0] == 3 && order[1] == 2 && order[2] == 1);
    vexrt_collect();
    assert(vexrt_live_objects() == 0);
    vexrt_shutdown();
    return 0;
}`
	executable := compileHarness(t, program)
	cmd := exec.Command(executable)
	cmd.Env = append(os.Environ(), "VEX_GC_STRESS=1")
	if output, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("defer LIFO/GC-root test failed: %v\n%s", err, output)
	}
}

func TestRuntimeNestedDeferStacksPreserveRootOrder(t *testing.T) {
	program := `#include "runtime.h"
#include <assert.h>
#include <stddef.h>
#include <stdint.h>
typedef struct Payload { uint64_t value; } Payload;
static const VexDescriptor payload_descriptor = { sizeof(Payload), 0, NULL, 0, 0, NULL };
static VexDeferEntry *nested_head;
static uint64_t order[2];
static size_t calls;
static void record(void *raw) {
    Payload *payload = raw;
    vexrt_collect();
    order[calls++] = payload->value;
}
static void defer_nested(void *raw) {
    vexrt_defer_push(&nested_head, raw, record);
    vexrt_defer_run(&nested_head);
    record(raw);
}
int main(void) {
    vexrt_init(5);
    VexDeferEntry *outer_head = NULL;
    Payload *payload = vexrt_alloc(&payload_descriptor);
    payload->value = 42;
    vexrt_defer_push(&outer_head, payload, defer_nested);
    payload = NULL;
    vexrt_defer_run(&outer_head);
    assert(outer_head == NULL && nested_head == NULL);
    assert(calls == 2 && order[0] == 42 && order[1] == 42);
    vexrt_collect();
    assert(vexrt_live_objects() == 0);
    vexrt_shutdown();
    return 0;
}`
	executable := compileHarness(t, program)
	cmd := exec.Command(executable)
	cmd.Env = append(os.Environ(), "VEX_GC_STRESS=1")
	if output, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("nested defer/root-order test failed: %v\n%s", err, output)
	}
}

func TestRuntimeShutdownRejectsActiveDeferEntries(t *testing.T) {
	executable := compileHarness(t, `#include "runtime.h"
static void noop(void *payload) { (void)payload; }
int main(void) {
    vexrt_init(5);
    VexDeferEntry *head = NULL;
    vexrt_defer_push(&head, NULL, noop);
    vexrt_shutdown();
    return 0;
}`)
	output, err := exec.Command(executable).CombinedOutput()
	exit, ok := err.(*exec.ExitError)
	if !ok || exit.ExitCode() != 70 || !strings.Contains(string(output), "runtime shutdown with active deferred calls") {
		t.Fatalf("shutdown with active defer entry: exit=%v output=%q err=%v", exit, output, err)
	}
}

func TestRuntimeAllocationCollectionKeepsRootedGraphsAlive(t *testing.T) {
	program := `#include "runtime.h"
#include <assert.h>
#include <stddef.h>
#include <stdint.h>
typedef struct Node { struct Node *next; uint64_t value; } Node;
static const size_t pointer_offsets[] = { offsetof(Node, next) };
static const VexDescriptor node_descriptor = { sizeof(Node), 1, pointer_offsets, 0, 0, NULL };
int main(void) {
    const size_t count = 40000;
    vexrt_init(5);
    Node *head = NULL;
    VexRoot head_root;
    vexrt_root_push(&head_root, (void **)&head);
    for (size_t i = 0; i < count; ++i) {
        Node *node = vexrt_alloc(&node_descriptor);
        node->next = head;
        node->value = i;
        head = node;
    }
    assert(vexrt_live_objects() == count);
    size_t visited = 0;
    for (Node *node = head; node != NULL; node = node->next) {
        assert(node->value == count - visited - 1);
        ++visited;
    }
    assert(visited == count);
    vexrt_root_pop(&head_root);
    head = NULL;
    vexrt_collect();
    assert(vexrt_live_objects() == 0);
    vexrt_shutdown();
    return 0;
}`
	executable := compileHarness(t, program)
	if output, err := exec.Command(executable).CombinedOutput(); err != nil {
		t.Fatalf("allocation-triggered collection failed: %v\n%s", err, output)
	}
}

func TestRuntimeInteriorPointerRootRetainsManagedOwner(t *testing.T) {
	program := `#include "runtime.h"
#include <assert.h>
#include <stddef.h>
#include <stdint.h>
typedef struct Owner { uint64_t prefix; uint64_t value; } Owner;
typedef struct Holder { uint64_t *field_reference; } Holder;
static const size_t holder_pointer_offsets[] = { offsetof(Holder, field_reference) };
static const VexDescriptor owner_descriptor = { sizeof(Owner), 0, NULL, 0, 0, NULL };
static const VexDescriptor holder_descriptor = { sizeof(Holder), 1, holder_pointer_offsets, 0, 0, NULL };
int main(void) {
    vexrt_init(5);
    Owner *owner = vexrt_alloc(&owner_descriptor);
    VexRoot owner_root;
    vexrt_root_push(&owner_root, (void **)&owner);
    owner->value = 8675309;
    Holder *holder = vexrt_alloc(&holder_descriptor);
    holder->field_reference = &owner->value;
    VexRoot holder_root;
    vexrt_root_push(&holder_root, (void **)&holder);
    owner = NULL;
    vexrt_collect();
    assert(vexrt_live_objects() == 2);
    assert(*holder->field_reference == 8675309);
    vexrt_root_pop(&holder_root);
    holder = NULL;
    vexrt_root_pop(&owner_root);
    vexrt_collect();
    assert(vexrt_live_objects() == 0);

    owner = vexrt_alloc(&owner_descriptor);
    owner->value = 314159;
    uint64_t *field_reference = &owner->value;
    VexRoot field_root;
    vexrt_root_push(&field_root, (void **)&field_reference);
    owner = NULL;
    vexrt_collect();
    assert(vexrt_live_objects() == 1);
    assert(*field_reference == 314159);
    vexrt_root_pop(&field_root);
    field_reference = NULL;
    vexrt_collect();
    assert(vexrt_live_objects() == 0);
    vexrt_shutdown();
    return 0;
}`
	executable := compileHarness(t, program)
	if output, err := exec.Command(executable).CombinedOutput(); err != nil {
		t.Fatalf("interior-pointer root did not retain its managed owner: %v\n%s", err, output)
	}
}

func TestRuntimeGCStressCollectsBeforeEveryAllocation(t *testing.T) {
	program := `#include "runtime.h"
#include <assert.h>
#include <stddef.h>
#include <stdint.h>
typedef struct Node { struct Node *next; uint64_t value; } Node;
static const size_t pointer_offsets[] = { offsetof(Node, next) };
static const VexDescriptor node_descriptor = { sizeof(Node), 1, pointer_offsets, 0, 0, NULL };
int main(void) {
    const size_t count = 64;
    vexrt_init(5);
    Node *head = NULL;
    VexRoot head_root;
    vexrt_root_push(&head_root, (void **)&head);
    for (size_t i = 0; i < count; ++i) {
        Node *node = vexrt_alloc(&node_descriptor);
        node->next = head;
        node->value = i;
        head = node;
        assert(vexrt_collection_count() == i + 1);
    }
    assert(vexrt_live_objects() == count);
    size_t visited = 0;
    for (Node *node = head; node != NULL; node = node->next) {
        assert(node->value == count - visited - 1);
        ++visited;
    }
    assert(visited == count);
    vexrt_root_pop(&head_root);
    head = NULL;
    vexrt_collect();
    assert(vexrt_collection_count() == count + 1);
    assert(vexrt_live_objects() == 0);
    vexrt_shutdown();
    return 0;
}`
	executable := compileHarness(t, program)
	cmd := exec.Command(executable)
	cmd.Env = append(os.Environ(), "VEX_GC_STRESS=1")
	if output, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("collect-at-every-allocation stress failed: %v\n%s", err, output)
	}
}

func TestRuntimeGCStressPreservesRecursiveAggregateGraph(t *testing.T) {
	program := `#include "runtime.h"
#include <assert.h>
#include <stddef.h>
#include <stdint.h>
typedef struct Node Node;
typedef struct Pair Pair;
struct Node { Pair *links; uint64_t value; };
struct Pair { Node *left; Node *right; };
static const size_t node_pointer_offsets[] = { offsetof(Node, links) };
static const VexDescriptor node_descriptor = { sizeof(Node), 1, node_pointer_offsets, 0, 0, NULL };
static const size_t pair_pointer_offsets[] = { offsetof(Pair, left), offsetof(Pair, right) };
static const VexDescriptor pair_descriptor = { sizeof(Pair), 2, pair_pointer_offsets, 0, 0, NULL };
int main(void) {
    const size_t count = 96;
    vexrt_init(5);
    Node *head = vexrt_alloc(&node_descriptor);
    head->value = 0;
    VexRoot head_root;
    vexrt_root_push(&head_root, (void **)&head);
    Pair *pair = NULL;
    VexRoot pair_root;
    vexrt_root_push(&pair_root, (void **)&pair);
    Node *next = NULL;
    VexRoot next_root;
    vexrt_root_push(&next_root, (void **)&next);
    for (size_t i = 0; i < count; ++i) {
        pair = vexrt_alloc(&pair_descriptor);
        next = vexrt_alloc(&node_descriptor);
        next->value = i + 1;
        pair->left = head;
        pair->right = next;
        next->links = pair;
        head = next;
        assert(vexrt_collection_count() == 2 * i + 3);
    }
    assert(vexrt_live_objects() == 1 + 2 * count);
    Node *node = head;
    for (size_t expected = count; expected > 0; --expected) {
        assert(node->value == expected);
        Pair *links = node->links;
        assert(links != NULL && links->right == node);
        node = links->left;
    }
    assert(node->value == 0);
    vexrt_root_pop(&next_root);
    vexrt_root_pop(&pair_root);
    vexrt_root_pop(&head_root);
    head = NULL;
    pair = NULL;
    next = NULL;
    vexrt_collect();
    assert(vexrt_collection_count() == 2 * count + 2);
    assert(vexrt_live_objects() == 0);
    vexrt_shutdown();
    return 0;
}`
	executable := compileHarness(t, program)
	cmd := exec.Command(executable)
	cmd.Env = append(os.Environ(), "VEX_GC_STRESS=1")
	if output, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("recursive aggregate graph stress failed: %v\n%s", err, output)
	}
}

func TestRuntimeAcceptsDuplicatePointerOffsets(t *testing.T) {
	program := `#include "runtime.h"
#include <assert.h>
#include <stddef.h>
typedef struct Node { void *child; } Node;
static const size_t offsets[] = { offsetof(Node, child), offsetof(Node, child) };
static const VexDescriptor node_descriptor = { sizeof(Node), 2, offsets, 0, 0, NULL };
int main(void) {
    vexrt_init(5);
    Node *node = vexrt_alloc(&node_descriptor);
    VexRoot root;
    vexrt_root_push(&root, (void **)&node);
    node->child = vexrt_alloc_bytes(1);
    vexrt_collect();
    assert(vexrt_live_objects() == 2);
    vexrt_root_pop(&root);
    node = NULL;
    vexrt_collect();
    assert(vexrt_live_objects() == 0);
    vexrt_shutdown();
    return 0;
}`
	executable := compileHarness(t, program)
	if output, err := exec.Command(executable).CombinedOutput(); err != nil {
		t.Fatalf("duplicate pointer offsets should remain safe to scan: %v\n%s", err, output)
	}
}

func TestRuntimeTaggedDescriptorScansOnlyActiveVariant(t *testing.T) {
	program := `#include "runtime.h"
#include <assert.h>
#include <stddef.h>
#include <stdint.h>
typedef struct Leaf { uint64_t value; } Leaf;
typedef struct Tagged { uint32_t tag; uint32_t padding; Leaf *left; Leaf *right; } Tagged;
static const VexDescriptor leaf_descriptor = { sizeof(Leaf), 0, NULL, 0, 0, NULL };
static const size_t left_offsets[] = { offsetof(Tagged, left) };
static const size_t right_offsets[] = { offsetof(Tagged, right) };
static const VexVariantDescriptor variants[] = {
    { 1, left_offsets },
    { 1, right_offsets },
};
static const VexDescriptor tagged_descriptor = {
    sizeof(Tagged), 0, NULL, offsetof(Tagged, tag), 2, variants
};
int main(void) {
    vexrt_init(5);
    Tagged *first = NULL;
    Tagged *second = NULL;
    VexRoot first_root, second_root;
    vexrt_root_push(&first_root, (void **)&first);
    vexrt_root_push(&second_root, (void **)&second);
    first = vexrt_alloc(&tagged_descriptor);
    second = vexrt_alloc(&tagged_descriptor);
    first->tag = 0;
    first->left = vexrt_alloc(&leaf_descriptor);
    first->right = vexrt_alloc(&leaf_descriptor);
    second->tag = 1;
    second->right = vexrt_alloc(&leaf_descriptor);
    second->left = vexrt_alloc(&leaf_descriptor);
    first->left->value = 11;
    second->right->value = 22;
    vexrt_collect();
    assert(vexrt_live_objects() == 4);
    assert(first->left->value == 11);
    assert(second->right->value == 22);
    vexrt_root_pop(&second_root);
    vexrt_root_pop(&first_root);
    first = NULL;
    second = NULL;
    vexrt_collect();
    assert(vexrt_live_objects() == 0);
    vexrt_shutdown();
    return 0;
}`
	executable := compileHarness(t, program)
	cmd := exec.Command(executable)
	cmd.Env = append(os.Environ(), "VEX_GC_STRESS=1")
	if output, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("tag-aware enum tracing failed: %v\n%s", err, output)
	}
}

func TestRuntimeRejectsInvalidGCStressSetting(t *testing.T) {
	executable := compileHarness(t, "#include \"runtime.h\"\nint main(void) { vexrt_init(5); return 0; }")
	cmd := exec.Command(executable)
	cmd.Env = append(os.Environ(), "VEX_GC_STRESS=often")
	output, err := cmd.CombinedOutput()
	exit, ok := err.(*exec.ExitError)
	if !ok || exit.ExitCode() != 70 || !strings.Contains(string(output), "VEX_GC_STRESS must be 0 or 1") {
		t.Fatalf("invalid GC stress result: exit=%v output=%q err=%v", exit, output, err)
	}
}

func TestRuntimeRejectsInvalidDescriptorsAndRootOrder(t *testing.T) {
	for name, program := range map[string]string{
		"descriptor bounds": `#include "runtime.h"
int main(void) { const size_t offset[] = { 8 }; const VexDescriptor d = { 8, 1, offset, 0, 0, NULL }; vexrt_init(5); (void)vexrt_alloc(&d); }`,
		"descriptor alignment": `#include "runtime.h"
int main(void) { const size_t offset[] = { 1 }; const VexDescriptor d = { 16, 1, offset, 0, 0, NULL }; vexrt_init(5); (void)vexrt_alloc(&d); }`,
		"tagged descriptor tag bounds": `#include "runtime.h"
#include <stddef.h>
#include <stdint.h>
typedef struct Tagged { uint32_t tag; } Tagged;
static const VexVariantDescriptor variants[] = { { 0, NULL } };
static const VexDescriptor d = { sizeof(Tagged), 0, NULL, sizeof(Tagged), 1, variants };
int main(void) { vexrt_init(5); (void)vexrt_alloc(&d); }`,
		"tagged descriptor pointer bounds": `#include "runtime.h"
#include <stddef.h>
#include <stdint.h>
typedef struct Tagged { uint32_t tag; void *pointer; } Tagged;
static const size_t offsets[] = { sizeof(Tagged) };
static const VexVariantDescriptor variants[] = { { 1, offsets } };
static const VexDescriptor d = { sizeof(Tagged), 0, NULL, offsetof(Tagged, tag), 1, variants };
int main(void) { vexrt_init(5); (void)vexrt_alloc(&d); }`,
		"tagged descriptor tag overlap": `#include "runtime.h"
#include <stddef.h>
#include <stdint.h>
typedef struct Tagged { uint32_t tag; void *pointer; } Tagged;
static const size_t offsets[] = { 0 };
static const VexVariantDescriptor variants[] = { { 1, offsets } };
static const VexDescriptor d = { sizeof(Tagged), 0, NULL, offsetof(Tagged, tag), 1, variants };
int main(void) { vexrt_init(5); (void)vexrt_alloc(&d); }`,
		"invalid enum tag": `#include "runtime.h"
#include <stddef.h>
#include <stdint.h>
typedef struct Tagged { uint32_t tag; } Tagged;
static const VexVariantDescriptor variants[] = { { 0, NULL } };
static const VexDescriptor d = { sizeof(Tagged), 0, NULL, offsetof(Tagged, tag), 1, variants };
int main(void) { vexrt_init(5); Tagged *value = vexrt_alloc(&d); value->tag = 1; VexRoot root; vexrt_root_push(&root, (void **)&value); vexrt_collect(); }`,
		"root order": `#include "runtime.h"
int main(void) { vexrt_init(5); void *a = 0, *b = 0; VexRoot first, second; vexrt_root_push(&first, &a); vexrt_root_push(&second, &b); vexrt_root_pop(&first); }`,
	} {
		t.Run(name, func(t *testing.T) {
			executable := compileHarness(t, program)
			output, err := exec.Command(executable).CombinedOutput()
			exit, ok := err.(*exec.ExitError)
			if !ok || exit.ExitCode() != 70 || !strings.Contains(string(output), "vex:") {
				t.Fatalf("invariant failure result: exit=%v output=%q err=%v", exit, output, err)
			}
		})
	}
}
