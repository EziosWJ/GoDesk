package update

import (
	"archive/tar"
	"bufio"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"runtime"
	"strings"
	"time"

	"golang.org/x/mod/semver"
)

const latestReleaseURL = "https://api.github.com/repos/EziosWJ/GoDesk/releases/latest"

type release struct {
	Tag        string `json:"tag_name"`
	Draft      bool   `json:"draft"`
	Prerelease bool   `json:"prerelease"`
	Assets     []struct {
		Name string `json:"name"`
		URL  string `json:"browser_download_url"`
	} `json:"assets"`
}

func latest(ctx context.Context, client *http.Client) (release, error) {
	var r release
	body, err := get(ctx, client, latestReleaseURL)
	if err != nil {
		return r, err
	}
	defer body.Close()
	if err := json.NewDecoder(body).Decode(&r); err != nil {
		return r, err
	}
	if r.Draft || r.Prerelease || !semver.IsValid(r.Tag) || semver.Prerelease(r.Tag) != "" {
		return r, fmt.Errorf("无法使用发布版本 %q", r.Tag)
	}
	return r, nil
}

func archiveName(tag, arch string) (string, error) {
	switch arch {
	case "arm":
		arch = "armv7"
	case "386", "amd64", "arm64", "riscv64", "loong64":
	default:
		return "", fmt.Errorf("发布包不支持当前架构 %q", arch)
	}
	return fmt.Sprintf("godesk_%s_linux_%s.tar.gz", tag, arch), nil
}

func (r release) asset(name string) (string, error) {
	for _, asset := range r.Assets {
		if asset.Name == name && asset.URL != "" {
			return asset.URL, nil
		}
	}
	return "", fmt.Errorf("发布 %s 缺少 %s", r.Tag, name)
}

func (r release) prepare(ctx context.Context, client *http.Client, archive, candidate string) (string, error) {
	name, err := archiveName(r.Tag, runtime.GOARCH)
	if err != nil {
		return "", err
	}
	archiveURL, err := r.asset(name)
	if err != nil {
		return "", err
	}
	sumsURL, err := r.asset("SHA256SUMS")
	if err != nil {
		return "", err
	}

	sums, err := get(ctx, client, sumsURL)
	if err != nil {
		return "", fmt.Errorf("下载 SHA256SUMS: %w", err)
	}
	want, err := checksum(sums, name)
	sums.Close()
	if err != nil {
		return "", err
	}
	if err := fetchArchive(ctx, client, archiveURL, archive, want); err != nil {
		return "", fmt.Errorf("下载或校验 %s: %w", name, err)
	}
	if err := extract(archive, candidate); err != nil {
		return "", fmt.Errorf("解包 %s: %w", name, err)
	}
	versionCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	out, err := exec.CommandContext(versionCtx, candidate, "--version").Output()
	if err != nil {
		return "", fmt.Errorf("读取候选二进制版本: %w", err)
	}
	build := strings.TrimSpace(string(out))
	if !matchesTag(build, r.Tag) {
		return "", fmt.Errorf("候选二进制构建标识 %q 与发布 %s 不符或缺少提交和构建时间", build, r.Tag)
	}
	return build, nil
}

func matchesTag(build, tag string) bool {
	metadata, prefix := strings.CutPrefix(build, "godesk "+tag+" (")
	metadata, suffix := strings.CutSuffix(metadata, ")")
	commit, date, found := strings.Cut(metadata, ", ")
	_, err := time.Parse(time.RFC3339, date)
	return prefix && suffix && found && commit != "" && err == nil
}

func get(ctx context.Context, client *http.Client, endpoint string) (io.ReadCloser, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return nil, err
	}
	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode != http.StatusOK {
		resp.Body.Close()
		return nil, fmt.Errorf("GET %s: %s", req.URL, resp.Status)
	}
	return resp.Body, nil
}

func checksum(r io.Reader, name string) (string, error) {
	lines := bufio.NewScanner(r)
	digest := ""
	for lines.Scan() {
		entry := strings.Fields(lines.Text())
		if len(entry) != 2 || strings.TrimPrefix(entry[1], "*") != name {
			continue
		}
		decoded, err := hex.DecodeString(entry[0])
		if err != nil || len(decoded) != sha256.Size || digest != "" {
			return "", fmt.Errorf("SHA256SUMS 中 %s 的校验值无效或重复", name)
		}
		digest = strings.ToLower(entry[0])
	}
	if err := lines.Err(); err != nil {
		return "", err
	}
	if digest == "" {
		return "", fmt.Errorf("SHA256SUMS 中缺少 %s 的校验值", name)
	}
	return digest, nil
}

func fetchArchive(ctx context.Context, client *http.Client, endpoint, path, want string) error {
	body, err := get(ctx, client, endpoint)
	if err != nil {
		return err
	}
	defer body.Close()
	file, err := os.Create(path)
	if err != nil {
		return err
	}
	digest := sha256.New()
	_, err = io.Copy(io.MultiWriter(file, digest), body)
	if err := errors.Join(err, file.Close()); err != nil {
		return err
	}
	if hex.EncodeToString(digest.Sum(nil)) != want {
		return errors.New("SHA-256 校验失败")
	}
	return nil
}

func extract(archive, candidate string) error {
	file, err := os.Open(archive)
	if err != nil {
		return err
	}
	defer file.Close()
	compressed := bufio.NewReader(file)
	zip, err := gzip.NewReader(compressed)
	if err != nil {
		return err
	}
	defer zip.Close()
	zip.Multistream(false)
	files := tar.NewReader(zip)
	header, err := files.Next()
	if err != nil {
		return err
	}
	if header.Name != "godesk" || header.Typeflag != tar.TypeReg {
		return errors.New("归档必须只包含一个 godesk 普通文件")
	}
	out, err := os.OpenFile(candidate, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o700)
	if err != nil {
		return err
	}
	_, err = io.Copy(out, files)
	if err := errors.Join(err, out.Sync(), out.Close()); err != nil {
		return err
	}
	_, err = files.Next()
	if err != io.EOF {
		return errors.New("归档必须只包含一个 godesk 普通文件")
	}
	// Read through the gzip trailer, then reject appended members.
	if _, err := io.Copy(io.Discard, zip); err != nil {
		return err
	}
	if _, err := compressed.Peek(1); err != io.EOF {
		return errors.New("gzip 归档含多余内容")
	}
	return nil
}
