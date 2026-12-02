package update

import (
	"bufio"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"
	"time"

	"godesk/internal/buildinfo"

	"golang.org/x/sys/unix"
)

const (
	prepared byte = 1
	replaced byte = 2
)

type restartResult struct {
	PID   int
	Build string
	Error string
}

// Serve registers the installation before starting the service. The readiness
// callback must be called with the HTTP listener once it is serving requests.
func Serve(ctx context.Context, run func(context.Context, func(net.Addr) error) error) (err error) {
	path, err := executable()
	if err != nil {
		return err
	}
	name := instanceAddress(path, os.Getpid())
	listener, handoff, err := inheritedSockets(name)
	if err != nil {
		return fmt.Errorf("接管重启连接: %w", err)
	}
	if handoff != nil {
		defer func() {
			if handoff != nil {
				report(handoff, err)
			}
		}()
	}
	if listener == nil {
		listener, err = register(ctx, path, name)
		if err != nil {
			return err
		}
	}
	defer listener.Close()

	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	request := make(chan *net.UnixConn, 1)
	go watch(ctx, listener, request, cancel)
	err = run(ctx, func(addr net.Addr) error {
		if handoff == nil {
			return nil
		}
		if err := checkHealth(ctx, addr); err != nil {
			cancel()
			return err
		}
		report(handoff, nil)
		handoff = nil
		return nil
	})
	select {
	case conn := <-request:
		if err == nil {
			err = restart(path, listener, conn)
		}
		report(conn, err)
	default:
	}
	return err
}

func register(ctx context.Context, path, name string) (*net.UnixListener, error) {
	current, err := os.Stat("/proc/self/exe")
	if err != nil {
		return nil, err
	}
	lock, err := lockInstallation(ctx, path, false)
	if err != nil {
		return nil, err
	}
	defer lock.Close()
	if err := checkInstallation(path, current); err != nil {
		return nil, err
	}
	listener, err := net.ListenUnix("unix", &net.UnixAddr{Name: name, Net: "unix"})
	if err != nil {
		return nil, fmt.Errorf("登记 GoDesk 实例: %w", err)
	}
	return listener, nil
}

func instancePrefix(path string) string {
	return fmt.Sprintf("@godesk-update-%x-", sha256.Sum256([]byte(path)))
}

func instanceAddress(path string, pid int) string {
	return instancePrefix(path) + strconv.Itoa(pid)
}

func runningPID(path string) (int, error) {
	f, err := os.Open("/proc/net/unix")
	if err != nil {
		return 0, fmt.Errorf("无法确认运行实例: %w", err)
	}
	defer f.Close()
	prefix := instancePrefix(path)
	lines := bufio.NewScanner(f)
	pid := 0
	for lines.Scan() {
		fields := strings.Fields(lines.Text())
		// The kernel marks listening stream sockets with Flags=00010000 and Type=0001.
		if len(fields) != 8 || fields[3] != "00010000" || fields[4] != "0001" {
			continue
		}
		suffix, found := strings.CutPrefix(fields[7], prefix)
		if !found {
			continue
		}
		number, err := strconv.Atoi(suffix)
		if err != nil || number <= 0 {
			return 0, fmt.Errorf("无法确认运行实例：无效的控制端点 %s", fields[7])
		}
		if pid != 0 {
			return 0, fmt.Errorf("安装路径 %s 有多个运行实例，请先停止多余实例", path)
		}
		pid = number
	}
	if err := lines.Err(); err != nil {
		return 0, fmt.Errorf("无法确认运行实例: %w", err)
	}
	return pid, nil
}

func watch(ctx context.Context, listener *net.UnixListener, request chan<- *net.UnixConn, cancel context.CancelFunc) {
	for ctx.Err() == nil {
		conn, err := listener.AcceptUnix()
		if err != nil {
			return
		}
		if err := acceptRestart(ctx, conn); err != nil {
			conn.Close()
			continue
		}
		request <- conn
		cancel()
		return
	}
}

func acceptRestart(ctx context.Context, conn *net.UnixConn) error {
	if err := checkCaller(conn); err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := conn.SetDeadline(time.Now().Add(prepareTimeout)); err != nil {
		return err
	}
	if _, err := conn.Write([]byte{prepared}); err != nil {
		return err
	}
	return readSignal(conn, replaced)
}

func readSignal(conn *net.UnixConn, want byte) error {
	var signal [1]byte
	if _, err := io.ReadFull(conn, signal[:]); err != nil {
		return err
	}
	if signal[0] != want {
		return errors.New("收到意外的重启信号")
	}
	return nil
}

func checkCaller(conn *net.UnixConn) error {
	cred, err := peerCredentials(conn)
	if err != nil {
		return err
	}
	if cred.Uid != uint32(os.Geteuid()) && cred.Uid != 0 {
		return fmt.Errorf("控制端点拒绝 UID %d", cred.Uid)
	}
	return nil
}

func peerCredentials(conn *net.UnixConn) (*unix.Ucred, error) {
	raw, err := conn.SyscallConn()
	if err != nil {
		return nil, err
	}
	var cred *unix.Ucred
	var getErr error
	if err := raw.Control(func(fd uintptr) {
		cred, getErr = unix.GetsockoptUcred(int(fd), unix.SOL_SOCKET, unix.SO_PEERCRED)
	}); err != nil {
		return nil, err
	}
	return cred, getErr
}

func restart(path string, listener *net.UnixListener, conn *net.UnixConn) error {
	listenFile, err := listener.File()
	if err != nil {
		return fmt.Errorf("复制实例控制端点: %w", err)
	}
	defer listenFile.Close()
	connFile, err := conn.File()
	if err != nil {
		return fmt.Errorf("复制重启交接连接: %w", err)
	}
	defer connFile.Close()
	// Pass only the control sockets across exec. Their bound address lets the
	// new process find them without changing its arguments or environment.
	for _, file := range []*os.File{listenFile, connFile} {
		if _, err := unix.FcntlInt(file.Fd(), unix.F_SETFD, 0); err != nil {
			return fmt.Errorf("保留重启交接连接: %w", err)
		}
	}
	return fmt.Errorf("执行新版 GoDesk: %w", unix.Exec(path, os.Args, os.Environ()))
}

func inheritedSockets(name string) (*net.UnixListener, *net.UnixConn, error) {
	entries, err := os.ReadDir("/proc/self/fd")
	if err != nil {
		return nil, nil, err
	}
	fds := make(map[int]int, 2)
	for _, entry := range entries {
		fd, err := strconv.Atoi(entry.Name())
		if err != nil || fd < 3 {
			continue
		}
		addr, err := unix.Getsockname(fd)
		sock, ok := addr.(*unix.SockaddrUnix)
		if err != nil || !ok || sock.Name != name {
			continue
		}
		listening, err := unix.GetsockoptInt(fd, unix.SOL_SOCKET, unix.SO_ACCEPTCONN)
		if err != nil {
			return nil, nil, err
		}
		if _, exists := fds[listening]; exists {
			return nil, nil, errors.New("重启交接套接字重复")
		}
		unix.CloseOnExec(fd)
		fds[listening] = fd
	}
	if len(fds) == 0 {
		return nil, nil, nil
	}
	if len(fds) != 2 {
		return nil, nil, errors.New("重启交接套接字不完整")
	}
	listenFile := os.NewFile(uintptr(fds[1]), name)
	defer listenFile.Close()
	connFile := os.NewFile(uintptr(fds[0]), name)
	defer connFile.Close()
	listener, err := net.FileListener(listenFile)
	if err != nil {
		return nil, nil, err
	}
	conn, err := net.FileConn(connFile)
	if err != nil {
		listener.Close()
		return nil, nil, err
	}
	handoff := conn.(*net.UnixConn)
	if err := checkCaller(handoff); err != nil {
		listener.Close()
		handoff.Close()
		return nil, nil, err
	}
	return listener.(*net.UnixListener), handoff, nil
}

func report(conn *net.UnixConn, err error) {
	defer conn.Close()
	_ = conn.SetWriteDeadline(time.Now().Add(time.Second))
	result := restartResult{PID: os.Getpid(), Build: "godesk " + buildinfo.Format()}
	if err != nil {
		result.Error = err.Error()
	}
	_ = json.NewEncoder(conn).Encode(result)
}

func checkHealth(ctx context.Context, addr net.Addr) error {
	tcp := *addr.(*net.TCPAddr)
	if tcp.IP.IsUnspecified() {
		if tcp.IP.To4() != nil {
			tcp.IP = net.IPv4(127, 0, 0, 1)
		} else {
			tcp.IP = net.IPv6loopback
		}
	}
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	transport := &http.Transport{}
	defer transport.CloseIdleConnections()
	endpoint := url.URL{Scheme: "http", Host: tcp.String(), Path: "/healthz"}
	resp, err := get(ctx, &http.Client{Transport: transport}, endpoint.String())
	if err != nil {
		return fmt.Errorf("检查新版 GoDesk 主数据库健康状态: %w", err)
	}
	defer resp.Body.Close()
	var status struct{ Status string }
	if err := json.NewDecoder(resp.Body).Decode(&status); err != nil {
		return fmt.Errorf("读取新版 GoDesk 健康状态: %w", err)
	}
	if status.Status != "ok" {
		return fmt.Errorf("新版 GoDesk 主数据库健康状态为 %q", status.Status)
	}
	return nil
}
