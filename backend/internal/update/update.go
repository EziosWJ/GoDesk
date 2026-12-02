// Package update installs official GoDesk releases and coordinates in-place
// restarts with GoDesk processes launched from the same Linux installation.
package update

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"godesk/internal/buildinfo"

	"golang.org/x/mod/semver"
	"golang.org/x/sys/unix"
)

const (
	prepareTimeout = 10 * time.Second
	restartTimeout = 45 * time.Second
)

// Run updates the installation used to invoke this command.
func Run(ctx context.Context, stdout io.Writer) error {
	fmt.Fprintf(stdout, "当前版本：%s\n", buildinfo.Format())
	version := strings.TrimSpace(buildinfo.Version)
	if !semver.IsValid(version) {
		return fmt.Errorf("当前版本 %q 无法比较，无法自动升级", version)
	}
	path, err := executable()
	if err != nil {
		return err
	}
	current, err := os.Stat("/proc/self/exe")
	if err != nil {
		return err
	}
	if err := checkInstallation(path, current); err != nil {
		return err
	}
	client := &http.Client{Timeout: 2 * time.Minute}
	r, err := latest(ctx, client)
	if err != nil {
		return fmt.Errorf("查询 GoDesk 最新发布: %w", err)
	}
	fmt.Fprintf(stdout, "目标版本：%s\n", r.Tag)
	if semver.Compare(r.Tag, version) <= 0 {
		fmt.Fprintln(stdout, "无需更新")
		return nil
	}

	stage, err := os.MkdirTemp(filepath.Dir(path), ".godesk-update-")
	if err != nil {
		return fmt.Errorf("创建升级暂存目录: %w", err)
	}
	defer os.RemoveAll(stage)
	candidate := filepath.Join(stage, "godesk")
	build, err := r.prepare(ctx, client, filepath.Join(stage, "release.tar.gz"), candidate)
	if err != nil {
		return err
	}

	lock, err := lockInstallation(ctx, path, true)
	if err != nil {
		return err
	}
	defer lock.Close()
	if err := checkInstallation(path, current); err != nil {
		return err
	}
	pid, err := runningPID(path)
	if err != nil {
		return err
	}

	var conn *net.UnixConn
	if pid != 0 {
		conn, err = prepareRestart(ctx, path, pid)
		if err != nil {
			return fmt.Errorf("实例 PID %d 未确认重启请求: %w", pid, err)
		}
		defer conn.Close()
		stop := context.AfterFunc(ctx, func() { conn.Close() })
		defer stop()
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	backup := path + ".previous"
	if err := replace(path, candidate, filepath.Join(stage, "previous"), backup, current); err != nil {
		return err
	}

	if conn != nil {
		if err := finishRestart(conn, pid, build); err != nil {
			return fmt.Errorf("已替换为 %s，但无法确认重启成功，旧二进制保存在 %s: %w", r.Tag, backup, err)
		}
		fmt.Fprintf(stdout, "已升级到 %s，实例 PID %d 已重启且主数据库健康。\n", r.Tag, pid)
	} else {
		fmt.Fprintf(stdout, "已安装 %s。\n", r.Tag)
	}
	fmt.Fprintf(stdout, "旧二进制：%s\n", backup)
	return nil
}

func executable() (string, error) {
	path, err := os.Executable()
	if err != nil {
		return "", err
	}
	return filepath.EvalSymlinks(path)
}

func checkInstallation(path string, running os.FileInfo) error {
	installed, err := os.Stat(path)
	if err != nil {
		return fmt.Errorf("检查当前安装 %s: %w", path, err)
	}
	if !os.SameFile(installed, running) {
		return fmt.Errorf("安装路径 %s 已变更，请用当前安装的二进制重试", path)
	}
	return nil
}

// Lock the directory so service users only need read access to the installation
// and the lock stays on the same inode when the executable is replaced.
func lockInstallation(ctx context.Context, path string, failIfBusy bool) (*os.File, error) {
	dir, err := os.Open(filepath.Dir(path))
	if err != nil {
		return nil, fmt.Errorf("打开安装目录: %w", err)
	}
	ticker := time.NewTicker(50 * time.Millisecond)
	defer ticker.Stop()
	for ctx.Err() == nil {
		err = unix.Flock(int(dir.Fd()), unix.LOCK_EX|unix.LOCK_NB)
		if err == nil {
			return dir, nil
		}
		if !errors.Is(err, unix.EWOULDBLOCK) {
			dir.Close()
			return nil, fmt.Errorf("锁定安装目录: %w", err)
		}
		if failIfBusy {
			dir.Close()
			return nil, errors.New("安装目录正用于其他启动或升级，请重试")
		}
		select {
		case <-ctx.Done():
		case <-ticker.C:
		}
	}
	dir.Close()
	return nil, ctx.Err()
}

func replace(path, candidate, stagedBackup, backup string, current os.FileInfo) error {
	info, err := os.Stat(candidate)
	if err != nil {
		return fmt.Errorf("检查候选二进制: %w", err)
	}
	owner := current.Sys().(*syscall.Stat_t)
	stagedOwner := info.Sys().(*syscall.Stat_t)
	if owner.Uid != stagedOwner.Uid || owner.Gid != stagedOwner.Gid {
		if err := os.Chown(candidate, int(owner.Uid), int(owner.Gid)); err != nil {
			return fmt.Errorf("保留二进制所有者和组: %w", err)
		}
	}
	if err := os.Chmod(candidate, current.Mode().Perm()); err != nil {
		return fmt.Errorf("保留可执行权限: %w", err)
	}
	if err := os.Link(path, stagedBackup); err != nil {
		return fmt.Errorf("保留旧二进制: %w", err)
	}
	if err := os.Rename(stagedBackup, backup); err != nil {
		return fmt.Errorf("保存旧二进制: %w", err)
	}
	if err := os.Rename(candidate, path); err != nil {
		return fmt.Errorf("替换二进制: %w", err)
	}
	return nil
}

func prepareRestart(ctx context.Context, path string, pid int) (*net.UnixConn, error) {
	ctx, cancel := context.WithTimeout(ctx, prepareTimeout)
	defer cancel()
	raw, err := (&net.Dialer{}).DialContext(ctx, "unix", instanceAddress(path, pid))
	if err != nil {
		return nil, err
	}
	conn := raw.(*net.UnixConn)
	stop := context.AfterFunc(ctx, func() { conn.Close() })
	defer stop()
	cred, err := peerCredentials(conn)
	if err == nil && int(cred.Pid) != pid {
		err = fmt.Errorf("控制端点的实际 PID 为 %d", cred.Pid)
	}
	if err == nil {
		var peerPath string
		peerPath, err = os.Readlink(fmt.Sprintf("/proc/%d/exe", pid))
		if err == nil && peerPath != path && strings.TrimSuffix(peerPath, " (deleted)") != path {
			err = fmt.Errorf("控制端点 PID %d 对应的安装路径为 %s", pid, peerPath)
		}
	}
	if err == nil {
		err = readSignal(conn, prepared)
	}
	if err != nil {
		conn.Close()
		return nil, err
	}
	return conn, nil
}

func finishRestart(conn *net.UnixConn, pid int, build string) error {
	if err := conn.SetDeadline(time.Now().Add(restartTimeout)); err != nil {
		return err
	}
	if _, err := conn.Write([]byte{replaced}); err != nil {
		return err
	}
	var result restartResult
	if err := json.NewDecoder(conn).Decode(&result); err != nil {
		return err
	}
	if result.Error != "" {
		return errors.New(result.Error)
	}
	if result.PID != pid || result.Build != build {
		return fmt.Errorf("实际构建标识为 %q（PID %d），期望 %q（PID %d）", result.Build, result.PID, build, pid)
	}
	return nil
}
