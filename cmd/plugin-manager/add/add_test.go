package add

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"testing"

	"github.com/sirupsen/logrus"
)

// savedPluginName returns the filename as saved by downloadBinary on the current platform.
func savedPluginName(name string) string {
	if runtime.GOOS == "windows" && !strings.EqualFold(filepath.Ext(name), ".exe") {
		return name + ".exe"
	}
	return name
}

func TestValidateFileInput(t *testing.T) {
	dir := t.TempDir()

	tests := []struct {
		name     string
		filename string
		wantErr  bool
	}{
		{name: "valid name", filename: "my-plugin", wantErr: false},
		{name: "empty name", filename: "", wantErr: true},
		{name: "dot", filename: ".", wantErr: true},
		{name: "dotdot", filename: "..", wantErr: true},
		{name: "forward slash", filename: "foo/bar", wantErr: true},
		{name: "back slash", filename: "foo\\bar", wantErr: true},
		{name: "traversal", filename: "../evil", wantErr: true},
		{name: "absolute path", filename: "/etc/passwd", wantErr: true},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if err := validateFileInput(dir, tt.filename); (err != nil) != tt.wantErr {
				t.Errorf("validateFileInput(%q, %q) error = %v, wantErr %v", dir, tt.filename, err, tt.wantErr)
			}
		})
	}
}

func TestValidateFileInputExistingFile(t *testing.T) {
	dir := t.TempDir()
	filename := "existing-plugin"
	if err := os.WriteFile(filepath.Join(dir, filename), []byte("x"), 0755); err != nil {
		t.Fatal(err)
	}

	if err := validateFileInput(dir, filename); err == nil {
		t.Errorf("expected error for existing file, got nil")
	}
}

func TestValidateFileInputExistingSymlink(t *testing.T) {
	dir := t.TempDir()
	filename := "broken-link"
	if err := os.Symlink(filepath.Join(dir, "does-not-exist"), filepath.Join(dir, filename)); err != nil {
		t.Fatal(err)
	}

	if err := validateFileInput(dir, filename); err == nil {
		t.Errorf("expected error for existing broken symlink, got nil")
	}
}

func TestDownloadBinaryHTTPResponse(t *testing.T) {
	tests := []struct {
		name       string
		statusCode int
		body       string
		wantErr    string
	}{
		{
			name:       "successful download",
			statusCode: http.StatusOK,
			body:       "plugin binary",
		},
		{
			name:       "not found",
			statusCode: http.StatusNotFound,
			body:       "not found",
			wantErr:    "404 Not Found",
		},
		{
			name:       "internal server error",
			statusCode: http.StatusInternalServerError,
			body:       "internal server error",
			wantErr:    "500 Internal Server Error",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.WriteHeader(tt.statusCode)
				_, _ = w.Write([]byte(tt.body))
			}))
			defer server.Close()

			pluginDir := filepath.Join(t.TempDir(), "plugins")
			err := downloadBinary(pluginDir, "plugin", server.URL, logrus.New())
			pluginPath := filepath.Join(pluginDir, savedPluginName("plugin"))

			if tt.wantErr != "" {
				if err == nil {
					t.Fatal("downloadBinary() returned nil error")
				}
				if !strings.Contains(err.Error(), server.URL) || !strings.Contains(err.Error(), tt.wantErr) {
					t.Errorf("downloadBinary() error = %q, want URL %q and status %q", err, server.URL, tt.wantErr)
				}
				if _, err := os.Stat(pluginPath); !os.IsNotExist(err) {
					t.Errorf("plugin file exists after failed download: %v", err)
				}
				if _, err := os.Stat(pluginDir); !os.IsNotExist(err) {
					t.Errorf("plugin directory exists after failed download: %v", err)
				}
				return
			}

			if err != nil {
				t.Fatalf("downloadBinary() returned error: %v", err)
			}
			contents, err := os.ReadFile(pluginPath)
			if err != nil {
				t.Fatalf("failed to read downloaded plugin: %v", err)
			}
			if string(contents) != tt.body {
				t.Errorf("downloaded plugin = %q, want %q", contents, tt.body)
			}
		})
	}
}

func TestDownloadBinaryCleanupOnPartialWrite(t *testing.T) {
	// Server writes partial data then abruptly closes the connection,
	// causing io.Copy to return an error after OpenFile has already created the file.
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Length", "1000")
		_, _ = w.Write([]byte("partial"))
		// Flush sends the headers and partial body before the panic closes the connection,
		// ensuring io.Copy receives data and fails mid-read rather than at the HTTP status check.
		w.(http.Flusher).Flush()
		panic(http.ErrAbortHandler)
	}))
	defer server.Close()

	pluginDir := filepath.Join(t.TempDir(), "plugins")

	err := downloadBinary(pluginDir, "plugin", server.URL, logrus.New())
	if err == nil {
		t.Fatal("downloadBinary() expected error from dropped connection, got nil")
	}

	// Partial file must have been removed so the user does not need to clean up manually.
	partialPath := filepath.Join(pluginDir, savedPluginName("plugin"))
	if _, statErr := os.Stat(partialPath); !os.IsNotExist(statErr) {
		t.Errorf("partial plugin file still exists after failed download: %v", statErr)
	}

	// A retry with a well-behaved server must succeed — no leftover file blocking O_EXCL.
	goodServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte("good plugin binary"))
	}))
	defer goodServer.Close()

	if err := downloadBinary(pluginDir, "plugin", goodServer.URL, logrus.New()); err != nil {
		t.Fatalf("retry downloadBinary() failed — leftover file may be blocking O_EXCL: %v", err)
	}
}

func TestDownloadBinaryUsesSafePermissions(t *testing.T) {
	tempDir := t.TempDir()
	source := filepath.Join(tempDir, "source")
	if err := os.WriteFile(source, []byte("plugin"), 0600); err != nil {
		t.Fatalf("failed to create source plugin: %v", err)
	}

	previousUmask := syscall.Umask(0)
	t.Cleanup(func() { syscall.Umask(previousUmask) })

	pluginDir := filepath.Join(tempDir, "plugins", "nested")
	if err := downloadBinary(pluginDir, "example", source, logrus.New()); err != nil {
		t.Fatalf("downloadBinary() error = %v", err)
	}

	dirInfo, err := os.Stat(pluginDir)
	if err != nil {
		t.Fatalf("failed to stat plugin directory: %v", err)
	}
	// Windows reports different permission bits; skip POSIX-specific mode checks there.
	if runtime.GOOS != "windows" {
		if got, want := dirInfo.Mode().Perm(), os.FileMode(0755); got != want {
			t.Errorf("plugin directory mode = %04o, want %04o", got, want)
		}
	}

	fileInfo, err := os.Stat(filepath.Join(pluginDir, savedPluginName("example")))
	if err != nil {
		t.Fatalf("failed to stat plugin binary: %v", err)
	}
	if runtime.GOOS != "windows" {
		if got, want := fileInfo.Mode().Perm(), os.FileMode(0755); got != want {
			t.Errorf("plugin binary mode = %04o, want %04o", got, want)
		}
	}
}

func TestDownloadBinarySecuresExistingPluginDirectory(t *testing.T) {
	tempDir := t.TempDir()
	source := filepath.Join(tempDir, "source")
	if err := os.WriteFile(source, []byte("plugin"), 0600); err != nil {
		t.Fatalf("failed to create source plugin: %v", err)
	}

	previousUmask := syscall.Umask(0)
	t.Cleanup(func() { syscall.Umask(previousUmask) })

	pluginDir := filepath.Join(tempDir, "plugins")
	if err := os.Mkdir(pluginDir, 0777); err != nil {
		t.Fatalf("failed to create plugin directory: %v", err)
	}

	if err := downloadBinary(pluginDir, "example", source, logrus.New()); err != nil {
		t.Fatalf("downloadBinary() error = %v", err)
	}

	dirInfo, err := os.Stat(pluginDir)
	if err != nil {
		t.Fatalf("failed to stat plugin directory: %v", err)
	}
	if got, want := dirInfo.Mode().Perm(), os.FileMode(0755); got != want {
		t.Errorf("plugin directory mode = %04o, want %04o", got, want)
	}
}

func TestDownloadBinaryPreservesSpecialDirectoryBits(t *testing.T) {
	tempDir := t.TempDir()
	source := filepath.Join(tempDir, "source")
	if err := os.WriteFile(source, []byte("plugin"), 0600); err != nil {
		t.Fatalf("failed to create source plugin: %v", err)
	}

	previousUmask := syscall.Umask(0)
	t.Cleanup(func() { syscall.Umask(previousUmask) })

	pluginDir := filepath.Join(tempDir, "plugins")
	if err := os.Mkdir(pluginDir, 0777); err != nil {
		t.Fatalf("failed to create plugin directory: %v", err)
	}
	// Mkdir does not apply setgid here, so set the special bits explicitly.
	if err := os.Chmod(pluginDir, os.ModeSetgid|os.ModeSticky|0777); err != nil {
		t.Fatalf("failed to set plugin directory mode: %v", err)
	}

	if err := downloadBinary(pluginDir, "example", source, logrus.New()); err != nil {
		t.Fatalf("downloadBinary() error = %v", err)
	}

	dirInfo, err := os.Stat(pluginDir)
	if err != nil {
		t.Fatalf("failed to stat plugin directory: %v", err)
	}
	const keptBits = os.ModeSetuid | os.ModeSetgid | os.ModeSticky | os.ModePerm
	got := dirInfo.Mode() & keptBits
	want := os.ModeSetgid | os.ModeSticky | 0755
	if got != want {
		t.Errorf("plugin directory mode = %04o, want %04o", got, want)
	}
}
