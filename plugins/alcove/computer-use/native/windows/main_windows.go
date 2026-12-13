//go:build windows

// This process only resolves the executable and prompts the local user.
// All observation and input goes through the bounded Cua Driver worker.
package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"unsafe"

	"golang.org/x/sys/windows"
)

func executable(pid uint32) string {
	h, err := windows.OpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION, false, pid)
	if err != nil {
		return ""
	}
	defer windows.CloseHandle(h)
	b := make([]uint16, 32768)
	n := uint32(len(b))
	if windows.QueryFullProcessImageName(h, 0, &b[0], &n) != nil {
		return ""
	}
	return windows.UTF16ToString(b[:n])
}

func resolve(q string) (uint32, string) {
	if pid, err := strconv.ParseUint(q, 10, 32); err == nil {
		return uint32(pid), executable(uint32(pid))
	}
	snap, err := windows.CreateToolhelp32Snapshot(windows.TH32CS_SNAPPROCESS, 0)
	if err != nil {
		return 0, ""
	}
	defer windows.CloseHandle(snap)
	var e windows.ProcessEntry32
	e.Size = uint32(unsafe.Sizeof(e))
	var pid uint32
	var path string
	for err = windows.Process32First(snap, &e); err == nil; err = windows.Process32Next(snap, &e) {
		name := windows.UTF16ToString(e.ExeFile[:])
		if !strings.EqualFold(name, filepath.Base(q)) && !strings.EqualFold(name, q+".exe") {
			continue
		}
		p := executable(e.ProcessID)
		if p == "" || filepath.IsAbs(q) && !strings.EqualFold(q, p) {
			continue
		}
		if pid != 0 {
			return 0, ""
		}
		pid, path = e.ProcessID, p
	}
	return pid, path
}

func main() {
	runtime.LockOSThread()
	if len(os.Args) != 3 {
		os.Exit(2)
	}
	pid, path := resolve(os.Args[1])
	if pid == 0 || path == "" {
		os.Exit(3)
	}
	mode := "仅限后台操作。"
	if os.Args[2] == "foreground" {
		mode = "允许切到前台操作。"
	}
	title, _ := windows.UTF16PtrFromString("Alcove · 电脑操作")
	msg, _ := windows.UTF16PtrFromString("允许 Alcove 在 5 分钟内操作这个应用？\n" + path + "\nPID " + strconv.FormatUint(uint64(pid), 10) + "\n\n允许读取窗口内容、截图和键鼠操作。控件和截图会发送给当前模型。" + mode + "可在 Alcove 中停止任务。")
	answer, _, _ := windows.NewLazySystemDLL("user32.dll").NewProc("MessageBoxW").Call(0, uintptr(unsafe.Pointer(msg)), uintptr(unsafe.Pointer(title)), 0x10134)
	runtime.KeepAlive(msg)
	runtime.KeepAlive(title)
	json.NewEncoder(os.Stdout).Encode(map[string]any{"approved": answer == 6 && executable(pid) == path, "pid": pid, "executable": path})
}
