package update

import (
	"bytes"
	"strings"
	"testing"
	"testing/synctest"
	"time"
)

func TestDownloadProgressReportsWhileWaiting(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var progress downloadProgress
		var output bytes.Buffer
		stop := progress.start(&output)
		defer stop()
		synctest.Wait()

		time.Sleep(5 * time.Second)
		synctest.Wait()
		if !strings.Contains(output.String(), "等待服务器发送发布包（5 秒未收到新数据）") {
			t.Fatalf("waiting progress = %q", output.String())
		}

		progress.total.Store(2 * bytesPerMiB)
		progress.Write(make([]byte, bytesPerMiB))
		time.Sleep(5 * time.Second)
		synctest.Wait()
		if !strings.Contains(output.String(), "[########--------]  50%  1.00 / 2.00 MiB") {
			t.Fatalf("download progress = %q", output.String())
		}

		time.Sleep(5 * time.Second)
		synctest.Wait()
		if !strings.Contains(output.String(), "1.00 / 2.00 MiB（5 秒未收到新数据）") {
			t.Fatalf("stalled download progress = %q", output.String())
		}
		if strings.Contains(output.String(), "\x1b") {
			t.Fatalf("redirected progress contains terminal escapes: %q", output.String())
		}
	})
}

func TestDownloadProgressWithoutContentLength(t *testing.T) {
	if got := formatDownloadProgress(bytesPerMiB, -1, 0); got != "已下载 1.00 MiB" {
		t.Errorf("progress = %q", got)
	}
}
