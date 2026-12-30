//go:build windows

package platform

import (
	"bytes"
	"context"
	"fmt"
	"os/exec"
	"strings"
	"sync"
	"time"
	"unicode/utf8"
	"unsafe"

	"golang.org/x/sys/windows"
	"golang.org/x/text/encoding/simplifiedchinese"
)

// IsPrivileged 判断当前进程是否属于管理员组。
func IsPrivileged() bool {
	var sid *windows.SID
	if err := windows.AllocateAndInitializeSid(&windows.SECURITY_NT_AUTHORITY, 2,
		windows.SECURITY_BUILTIN_DOMAIN_RID, windows.DOMAIN_ALIAS_RID_ADMINS,
		0, 0, 0, 0, 0, 0, &sid); err != nil {
		return false
	}
	defer windows.FreeSid(sid)
	member, err := windows.GetCurrentProcessToken().IsMember(sid)
	return err == nil && member
}

// DecodeOutput 解码 windows 控制台命令输出（中文系统常见为 GBK）。
func DecodeOutput(b []byte) string {
	s := string(b)
	if utf8.ValidString(s) {
		return strings.TrimPrefix(s, "\ufeff")
	}
	if out, err := simplifiedchinese.GBK.NewDecoder().Bytes(b); err == nil {
		return strings.TrimPrefix(string(out), "\ufeff")
	}
	return s
}

// RunPowerShell 执行 PowerShell 脚本（30s 超时），返回去空白后的输出。
func RunPowerShell(script string) (string, error) {
	full := "[Console]::OutputEncoding=[Text.Encoding]::UTF8; $OutputEncoding=[Text.Encoding]::UTF8; $ProgressPreference='SilentlyContinue'; $ErrorActionPreference='SilentlyContinue'; " + script
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "powershell", "-NoProfile", "-NonInteractive", "-ExecutionPolicy", "Bypass", "-Command", full)
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	err := cmd.Run()
	out := strings.TrimSpace(strings.TrimPrefix(stdout.String(), "\ufeff"))
	if err != nil {
		msg := strings.TrimSpace(stderr.String())
		if out != "" {
			return out, nil
		}
		return "", fmt.Errorf("%v: %s", err, msg)
	}
	return out, nil
}

var (
	procNameSnapOnce sync.Once
	procNameSnap     map[uint32]string
)

// SnapshotProcessNames 用 Toolhelp 快照建立 pid→进程名映射：快照不要求打开目标进程，
// 非管理员也能拿到受保护系统进程的名字（gopsutil v4 的 Name() 改为 OpenProcess 后拿不到）。
func SnapshotProcessNames() map[uint32]string {
	procNameSnapOnce.Do(func() {
		procNameSnap = map[uint32]string{}
		snap, err := windows.CreateToolhelp32Snapshot(windows.TH32CS_SNAPPROCESS, 0)
		if err != nil {
			return
		}
		defer windows.CloseHandle(snap)
		var pe windows.ProcessEntry32
		pe.Size = uint32(unsafe.Sizeof(pe))
		if err := windows.Process32First(snap, &pe); err != nil {
			return
		}
		for {
			if name := windows.UTF16ToString(pe.ExeFile[:]); name != "" {
				procNameSnap[pe.ProcessID] = name
			}
			if err := windows.Process32Next(snap, &pe); err != nil {
				break
			}
		}
	})
	return procNameSnap
}
