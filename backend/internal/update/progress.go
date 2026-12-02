package update

import (
	"fmt"
	"io"
	"os"
	"strings"
	"sync/atomic"
	"time"

	"golang.org/x/term"
)

const bytesPerMiB = 1024 * 1024

type downloadProgress struct {
	received atomic.Int64
	total    atomic.Int64
}

func (p *downloadProgress) Write(data []byte) (int, error) {
	p.received.Add(int64(len(data)))
	return len(data), nil
}

// start reports progress even when a network read is blocked. The returned
// function waits for the reporter so subsequent output starts on a clean line.
func (p *downloadProgress) start(output io.Writer) func() {
	file, ok := output.(*os.File)
	terminal := ok && term.IsTerminal(int(file.Fd()))
	interval := 5 * time.Second
	if terminal {
		interval = time.Second
	}

	done := make(chan struct{})
	stopped := make(chan struct{})
	go func() {
		defer close(stopped)
		ticker := time.NewTicker(interval)
		defer ticker.Stop()
		lastChange := time.Now()
		var lastReceived int64
		drewLine := false
		for {
			select {
			case <-done:
				if drewLine {
					fmt.Fprint(output, "\r\x1b[2K")
				}
				return
			case now := <-ticker.C:
				received := p.received.Load()
				if received != lastReceived {
					lastReceived, lastChange = received, now
				}
				status := formatDownloadProgress(received, p.total.Load(), now.Sub(lastChange))
				if terminal {
					fmt.Fprintf(output, "\r\x1b[2K%s", status)
					drewLine = true
				} else {
					fmt.Fprintln(output, status)
				}
			}
		}
	}()
	return func() {
		close(done)
		<-stopped
	}
}

func formatDownloadProgress(received, total int64, idle time.Duration) string {
	const barWidth = 16
	var status string
	switch {
	case total > 0:
		percent := int(min(100, float64(received)*100/float64(total)))
		filled := percent * barWidth / 100
		bar := strings.Repeat("#", filled) + strings.Repeat("-", barWidth-filled)
		status = fmt.Sprintf("[%s] %3d%%  %.2f / %.2f MiB", bar, percent, float64(received)/bytesPerMiB, float64(total)/bytesPerMiB)
	case total == 0 && received == 0:
		status = "等待服务器发送发布包"
	default:
		status = fmt.Sprintf("已下载 %.2f MiB", float64(received)/bytesPerMiB)
	}
	if idle >= 3*time.Second {
		status += fmt.Sprintf("（%d 秒未收到新数据）", int(idle/time.Second))
	}
	return status
}
