package main

import (
	"bytes"
	"fmt"
	"io"
	"net/http"
	"os"
	"runtime"
	"slices"
	"strings"
	"testing"

	"godesk/internal/buildinfo"
)

func setBuildInfo(t *testing.T, version, commit, date string) {
	t.Helper()
	oldVersion, oldCommit, oldDate := buildinfo.Version, buildinfo.Commit, buildinfo.Date
	buildinfo.Version, buildinfo.Commit, buildinfo.Date = version, commit, date
	t.Cleanup(func() {
		buildinfo.Version, buildinfo.Commit, buildinfo.Date = oldVersion, oldCommit, oldDate
	})
}

func TestVersionFlag(t *testing.T) {
	setBuildInfo(t, "v0.1.0", "abc1234", "2026-11-27T09:30:00Z")
	const want = "godesk v0.1.0 (abc1234, 2026-11-27T09:30:00Z)\n"
	for _, flag := range []string{"--version", "-version"} {
		var output bytes.Buffer
		if err := command(t.Context(), []string{flag}, &output); err != nil {
			t.Fatalf("%s: %v", flag, err)
		}
		if output.String() != want {
			t.Errorf("%s output = %q, want %q", flag, output.String(), want)
		}
	}
}

func TestVersionFlagDefaultsToDev(t *testing.T) {
	setBuildInfo(t, "dev", "", "")
	var output bytes.Buffer
	if err := command(t.Context(), []string{"--version"}, &output); err != nil {
		t.Fatal(err)
	}
	if want := "godesk dev\n"; output.String() != want {
		t.Errorf("output = %q, want %q", output.String(), want)
	}
}

func TestVersionFlagRejectsExtraArguments(t *testing.T) {
	var output bytes.Buffer
	if err := command(t.Context(), []string{"--version", "--listen", "127.0.0.1:0"}, &output); err == nil {
		t.Fatal("expected an error for extra arguments")
	}
	if output.Len() != 0 {
		t.Errorf("output = %q, want no output", output.String())
	}
}

func TestVersionFlagReportsUpdateProtocol(t *testing.T) {
	t.Chdir(t.TempDir())
	var output bytes.Buffer
	if err := command(t.Context(), []string{"--version", "--update-protocol"}, &output); err != nil {
		t.Fatal(err)
	}
	if got := output.String(); got != "1\n" {
		t.Errorf("update protocol = %q, want 1", got)
	}
	if _, err := os.Stat("data"); !os.IsNotExist(err) {
		t.Fatalf("checking update protocol created the data directory or stat failed: %v", err)
	}
}

func TestVersionFlagDoesNotCreateDataDirectory(t *testing.T) {
	t.Chdir(t.TempDir())
	var output bytes.Buffer
	if err := command(t.Context(), []string{"--version"}, &output); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat("data"); !os.IsNotExist(err) {
		t.Fatalf("data directory was created or stat failed: %v", err)
	}
}

func TestUnifiedHelp(t *testing.T) {
	t.Chdir(t.TempDir())
	var topLevel bytes.Buffer
	if err := command(t.Context(), []string{"--help"}, &topLevel); err != nil {
		t.Fatal(err)
	}
	for _, text := range []string{"godesk update", "--source=github|gitee", "--force", "godesk reset-password", "godesk --version", "-data-dir", "-listen"} {
		if !strings.Contains(topLevel.String(), text) {
			t.Errorf("help is missing %q", text)
		}
	}
	for _, args := range [][]string{{"-h"}, {"update", "--help"}, {"reset-password", "--help"}} {
		var output bytes.Buffer
		if err := command(t.Context(), args, &output); err != nil {
			t.Fatalf("%v: %v", args, err)
		}
		if output.String() != topLevel.String() {
			t.Errorf("%v produced different help: %q", args, output.String())
		}
	}
	if _, err := os.Stat("data"); !os.IsNotExist(err) {
		t.Fatalf("help created the data directory or stat failed: %v", err)
	}
}

func TestUpdateCommand(t *testing.T) {
	const github = "https://api.github.com/repos/EziosWJ/GoDesk/releases/latest"
	const gitee = "https://gitee.com/api/v5/repos/ezios/GoDesk/releases/latest"
	const sums = "https://gitee.com/ezios/GoDesk/releases/download/v0.1/SHA256SUMS"
	const archive = "https://gitee.com/ezios/GoDesk/releases/download/v0.1/archive"
	arch := runtime.GOARCH
	if arch == "arm" {
		arch = "armv7"
	}
	name := fmt.Sprintf("godesk_v0.1_linux_%s.tar.gz", arch)
	setBuildInfo(t, "v0.1.0", "abc1234", "2026-11-27T09:30:00Z")
	for _, tt := range []struct {
		name     string
		args     []string
		tag      string
		assets   string
		requests []string
		want     string
		wantErr  string
	}{
		{name: "unknown source", args: []string{"--source=other"}, wantErr: "未知下载源"},
		{name: "positional argument", args: []string{"extra"}, wantErr: "不接受位置参数"},
		{name: "default GitHub skips equal version", tag: "v0.1", requests: []string{github}, want: "无需更新"},
		{name: "Gitee skips equal version", args: []string{"--source=gitee"}, tag: "v0.1", requests: []string{gitee}, want: "无需更新"},
		{name: "force skips downgrade", args: []string{"--source=gitee", "--force"}, tag: "v0.0.9", requests: []string{gitee}, want: "无需更新"},
		{
			name: "newer GitHub release checks attachments", tag: "v0.2",
			requests: []string{github}, wantErr: "准备 github 发布 v0.2: 发布 v0.2 缺少 godesk_",
		},
		{
			name: "force checks missing Gitee attachment", args: []string{"--source=gitee", "--force"}, tag: "v0.1",
			assets:   fmt.Sprintf(`{"name":%q,"browser_download_url":%q}`, name, archive),
			requests: []string{gitee}, wantErr: "准备 gitee 发布 v0.1: 发布 v0.1 缺少 SHA256SUMS",
		},
		{
			name: "force verifies Gitee archive", args: []string{"--force", "--source=gitee"}, tag: "v0.1",
			assets:   fmt.Sprintf(`{"name":%q,"browser_download_url":%q},{"name":"SHA256SUMS","browser_download_url":%q}`, name, archive, sums),
			requests: []string{gitee, sums, archive}, wantErr: "SHA-256 校验失败",
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			var requests []string
			transport := http.DefaultTransport
			t.Cleanup(func() { http.DefaultTransport = transport })
			http.DefaultTransport = updateTransportFunc(func(r *http.Request) (*http.Response, error) {
				endpoint := r.URL.String()
				requests = append(requests, endpoint)
				var body string
				switch endpoint {
				case github, gitee:
					body = fmt.Sprintf(`{"tag_name":%q,"assets":[%s]}`, tt.tag, tt.assets)
				case sums:
					body = strings.Repeat("0", 64) + "  " + name + "\n"
				case archive:
					body = "bad archive"
				default:
					return nil, fmt.Errorf("unexpected request %s", endpoint)
				}
				return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(body))}, nil
			})
			var output bytes.Buffer
			err := command(t.Context(), append([]string{"update"}, tt.args...), &output)
			if tt.wantErr == "" {
				if err != nil {
					t.Fatal(err)
				}
			} else if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
				t.Errorf("error = %v, want substring %q", err, tt.wantErr)
			}
			if !strings.Contains(output.String(), tt.want) {
				t.Errorf("output = %q, want substring %q", output.String(), tt.want)
			}
			if !slices.Equal(requests, tt.requests) {
				t.Errorf("requests = %v, want %v", requests, tt.requests)
			}
		})
	}
}

type updateTransportFunc func(*http.Request) (*http.Response, error)

func (f updateTransportFunc) RoundTrip(r *http.Request) (*http.Response, error) {
	return f(r)
}
