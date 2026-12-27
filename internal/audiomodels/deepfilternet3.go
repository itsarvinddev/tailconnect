package audiomodels

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/itsarvinddev/tailconnect/internal/protocol"
)

const (
	DeepFilterNet3PackID         = "deepfilternet3"
	DeepFilterNet3Version        = "0.2.0"
	DefaultDeepFilterNet3BaseURL = "https://cdn.jsdelivr.net/npm/@workadventure/noise-suppression@0.2.0/dist/assets"

	maxAssetBytes = 25 * 1024 * 1024
)

type AssetSpec struct {
	Key            string
	FileName       string
	UpstreamPath   string
	ContentType    string
	ExpectedSHA256 string
	ExpectedBytes  int64
}

func DefaultDeepFilterNet3Assets() []AssetSpec {
	return []AssetSpec{
		{
			Key:            "worklet",
			FileName:       "deepfilternet-worklet-processor.js",
			UpstreamPath:   "deepfilternet-worklet-processor.js",
			ContentType:    "text/javascript; charset=utf-8",
			ExpectedSHA256: "e91ddfeb95288e1359d61c1828c39e46474e06c8bbb4789bcd7da32c4593bb52",
			ExpectedBytes:  21_759,
		},
		{
			Key:            "wasm",
			FileName:       "df_bg.wasm",
			UpstreamPath:   "deepfilternet/df_bg.wasm",
			ContentType:    "application/wasm",
			ExpectedSHA256: "8ebf2b217b80fc128505b993c8d7d7d892df5a845ab7a2516fed74b76e7fe708",
			ExpectedBytes:  14_643_565,
		},
		{
			Key:          "model",
			FileName:     "DeepFilterNet3_onnx.tar.gz",
			UpstreamPath: "deepfilternet/DeepFilterNet3_onnx.tar.gz",
			// libDF expects raw .tar.gz bytes; octet-stream avoids transparent gzip inflation by browsers.
			ContentType:    "application/octet-stream",
			ExpectedSHA256: "c94d91f70911001c946e0fabb4aa9adc37045f45a03b56008cb0c8244cb63616",
			ExpectedBytes:  7_983_136,
		},
	}
}

type ManagerConfig struct {
	RootDir    string
	BaseURL    string
	Assets     []AssetSpec
	HTTPClient *http.Client
}

type Manager struct {
	dir        string
	baseURL    string
	assets     []AssetSpec
	byFile     map[string]AssetSpec
	totalBytes int64
	client     *http.Client

	mu              sync.Mutex
	installing      bool
	downloadedBytes int64
	lastErr         string
	installDone     chan struct{}
}

func NewManager(cfg ManagerConfig) *Manager {
	root := strings.TrimSpace(cfg.RootDir)
	if root == "" {
		root = filepath.Join(os.TempDir(), "tailconnect-models")
	}
	baseURL := strings.TrimRight(strings.TrimSpace(cfg.BaseURL), "/")
	if baseURL == "" {
		if env := strings.TrimRight(strings.TrimSpace(os.Getenv("TAILCONNECT_DF3_BASE_URL")), "/"); env != "" {
			baseURL = env
		} else {
			baseURL = DefaultDeepFilterNet3BaseURL
		}
	}
	assets := cfg.Assets
	if len(assets) == 0 {
		assets = DefaultDeepFilterNet3Assets()
	}
	byFile := make(map[string]AssetSpec, len(assets))
	var total int64
	for _, a := range assets {
		byFile[a.FileName] = a
		total += a.ExpectedBytes
	}
	client := cfg.HTTPClient
	if client == nil {
		client = &http.Client{Timeout: 2 * time.Minute}
	}
	return &Manager{
		dir:        filepath.Join(root, DeepFilterNet3PackID),
		baseURL:    baseURL,
		assets:     assets,
		byFile:     byFile,
		totalBytes: total,
		client:     client,
	}
}

func (m *Manager) Status() protocol.AudioModelPackStatus {
	m.mu.Lock()
	installing := m.installing
	downloaded := m.downloadedBytes
	lastErr := m.lastErr
	m.mu.Unlock()

	installed, onDiskBytes := m.checkInstalledOnDisk()
	if installed {
		downloaded = onDiskBytes
		lastErr = ""
	}

	assetURLs := make(map[string]string, len(m.assets))
	for _, a := range m.assets {
		assetURLs[a.Key] = "/api/audio/models/" + DeepFilterNet3PackID + "/assets/" + a.FileName
	}

	return protocol.AudioModelPackStatus{
		ID:              DeepFilterNet3PackID,
		Name:            "DeepFilterNet3 Ultra",
		Version:         DeepFilterNet3Version,
		License:         "MIT / Apache-2.0",
		Installed:       installed,
		Installing:      installing,
		DownloadedBytes: downloaded,
		TotalBytes:      m.totalBytes,
		AssetURLs:       assetURLs,
		Error:           lastErr,
	}
}

func (m *Manager) Install(ctx context.Context) (protocol.AudioModelPackStatus, error) {
	if installed, _ := m.checkInstalledOnDisk(); installed {
		return m.Status(), nil
	}

	m.mu.Lock()
	if m.installing {
		done := m.installDone
		m.mu.Unlock()
		select {
		case <-done:
			st := m.Status()
			if !st.Installed && st.Error != "" {
				return st, errors.New(st.Error)
			}
			return st, nil
		case <-ctx.Done():
			return m.Status(), ctx.Err()
		}
	}
	m.installing = true
	m.downloadedBytes = 0
	m.lastErr = ""
	done := make(chan struct{})
	m.installDone = done
	m.mu.Unlock()

	err := m.runInstall(ctx)

	m.mu.Lock()
	m.installing = false
	if err != nil {
		m.lastErr = err.Error()
	} else {
		m.downloadedBytes = m.totalBytes
		m.lastErr = ""
	}
	close(done)
	m.installDone = nil
	m.mu.Unlock()

	return m.Status(), err
}

func (m *Manager) Remove() (protocol.AudioModelPackStatus, error) {
	m.mu.Lock()
	if m.installing {
		m.mu.Unlock()
		return m.Status(), errors.New("cannot remove model pack while install is in progress")
	}
	m.downloadedBytes = 0
	m.lastErr = ""
	m.mu.Unlock()

	if err := os.RemoveAll(m.dir); err != nil {
		return m.Status(), fmt.Errorf("remove deepfilternet3 models: %w", err)
	}
	return m.Status(), nil
}

func (m *Manager) ServeAsset(w http.ResponseWriter, r *http.Request, fileName string) {
	spec, ok := m.byFile[fileName]
	if !ok {
		http.NotFound(w, r)
		return
	}
	fullPath := filepath.Join(m.dir, spec.FileName)
	f, err := os.Open(fullPath)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	defer func() { _ = f.Close() }()

	info, err := f.Stat()
	if err != nil || info.IsDir() {
		http.NotFound(w, r)
		return
	}

	w.Header().Set("Content-Type", spec.ContentType)
	w.Header().Set("Cache-Control", "public, max-age=31536000, immutable")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	// Clear HTTP Content-Encoding so browsers do not transparently inflate .tar.gz archives before libDF reads them.
	w.Header().Del("Content-Encoding")
	http.ServeContent(w, r, spec.FileName, info.ModTime(), f)
}

func (m *Manager) checkInstalledOnDisk() (bool, int64) {
	var sum int64
	for _, a := range m.assets {
		info, err := os.Stat(filepath.Join(m.dir, a.FileName))
		if err != nil || info.IsDir() {
			return false, 0
		}
		if a.ExpectedBytes > 0 && info.Size() != a.ExpectedBytes {
			return false, 0
		}
		sum += info.Size()
	}
	return len(m.assets) > 0, sum
}

func (m *Manager) runInstall(ctx context.Context) error {
	if err := os.MkdirAll(m.dir, 0o700); err != nil {
		return fmt.Errorf("create models dir: %w", err)
	}

	var completed int64
	for _, spec := range m.assets {
		targetPath := filepath.Join(m.dir, spec.FileName)
		if info, err := os.Stat(targetPath); err == nil && !info.IsDir() {
			if ok, _ := verifyFileSHA256(targetPath, spec.ExpectedSHA256); ok {
				completed += info.Size()
				m.setProgress(completed)
				continue
			}
		}

		url := m.baseURL + "/" + strings.TrimLeft(spec.UpstreamPath, "/")
		written, err := m.downloadAndVerify(ctx, url, targetPath, spec, completed)
		if err != nil {
			return err
		}
		completed += written
		m.setProgress(completed)
	}
	return nil
}

func (m *Manager) downloadAndVerify(
	ctx context.Context,
	url string,
	targetPath string,
	spec AssetSpec,
	priorBytes int64,
) (int64, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return 0, fmt.Errorf("build request for %s: %w", spec.FileName, err)
	}
	req.Header.Set("User-Agent", "TailConnect-ModelFetcher/1.0")
	// Disable net/http.Transport automatic gzip negotiation/decoding so .gz archives keep raw compressed bytes for SHA-256 verification.
	if strings.HasSuffix(spec.FileName, ".gz") {
		req.Header.Set("Accept-Encoding", "identity")
	}

	resp, err := m.client.Do(req)
	if err != nil {
		return 0, fmt.Errorf("download %s: %w", spec.FileName, err)
	}
	defer func() { _ = resp.Body.Close() }()

	if resp.StatusCode != http.StatusOK {
		return 0, fmt.Errorf("download %s: HTTP %d", spec.FileName, resp.StatusCode)
	}

	tmp, err := os.CreateTemp(m.dir, ".tmp-"+spec.FileName+"-*")
	if err != nil {
		return 0, fmt.Errorf("create temp file for %s: %w", spec.FileName, err)
	}
	tmpPath := tmp.Name()
	cleanup := func() {
		_ = tmp.Close()
		_ = os.Remove(tmpPath)
	}

	hasher := sha256.New()
	limited := io.LimitReader(resp.Body, maxAssetBytes+1)
	buf := make([]byte, 64*1024)
	var written int64
	for {
		n, readErr := limited.Read(buf)
		if n > 0 {
			written += int64(n)
			if written > maxAssetBytes {
				cleanup()
				return 0, fmt.Errorf("%s exceeds max allowed size (%d bytes)", spec.FileName, maxAssetBytes)
			}
			if _, wErr := tmp.Write(buf[:n]); wErr != nil {
				cleanup()
				return 0, fmt.Errorf("write %s: %w", spec.FileName, wErr)
			}
			_, _ = hasher.Write(buf[:n])
			m.setProgress(priorBytes + written)
		}
		if errors.Is(readErr, io.EOF) {
			break
		}
		if readErr != nil {
			cleanup()
			return 0, fmt.Errorf("read %s: %w", spec.FileName, readErr)
		}
	}

	if err := tmp.Chmod(0o644); err != nil {
		cleanup()
		return 0, fmt.Errorf("chmod %s: %w", spec.FileName, err)
	}
	if err := tmp.Close(); err != nil {
		_ = os.Remove(tmpPath)
		return 0, fmt.Errorf("close %s: %w", spec.FileName, err)
	}

	gotHash := hex.EncodeToString(hasher.Sum(nil))
	if spec.ExpectedSHA256 != "" && !strings.EqualFold(gotHash, spec.ExpectedSHA256) {
		_ = os.Remove(tmpPath)
		return 0, fmt.Errorf("sha256 mismatch for %s: got %s, want %s", spec.FileName, gotHash, spec.ExpectedSHA256)
	}
	if spec.ExpectedBytes > 0 && written != spec.ExpectedBytes {
		_ = os.Remove(tmpPath)
		return 0, fmt.Errorf("size mismatch for %s: got %d bytes, want %d", spec.FileName, written, spec.ExpectedBytes)
	}

	if err := os.Rename(tmpPath, targetPath); err != nil {
		_ = os.Remove(tmpPath)
		return 0, fmt.Errorf("commit %s: %w", spec.FileName, err)
	}
	return written, nil
}

func (m *Manager) setProgress(bytes int64) {
	m.mu.Lock()
	m.downloadedBytes = bytes
	m.mu.Unlock()
}

func verifyFileSHA256(filePath, want string) (bool, error) {
	if want == "" {
		return true, nil
	}
	f, err := os.Open(filePath)
	if err != nil {
		return false, err
	}
	defer func() { _ = f.Close() }()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return false, err
	}
	return strings.EqualFold(hex.EncodeToString(h.Sum(nil)), want), nil
}
