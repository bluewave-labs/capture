package config

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"testing"
)

func TestLoad(t *testing.T) {
	tests := []struct {
		name                    string
		port, apiSecret, listen string
		wantPort, wantListen    string
		wantErr                 error
	}{
		{"defaults", "", "secret", "", "59232", "0.0.0.0", nil},
		{"explicit values", "8080", "secret", "127.0.0.1", "8080", "127.0.0.1", nil},
		{"missing API secret", "8080", "", "", "", "", ErrMissingAPISecret},
		{"whitespace API secret", "8080", " \t ", "", "", "", ErrMissingAPISecret},
		{"API secret with spaces kept as given", "", " secret ", "", "59232", "0.0.0.0", nil},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cfg, err := Load(tt.port, tt.apiSecret, tt.listen)
			if !errors.Is(err, tt.wantErr) {
				t.Fatalf("Load error = %v, want %v", err, tt.wantErr)
			}
			if tt.wantErr != nil {
				if cfg != nil {
					t.Errorf("Load returned config %+v alongside an error", cfg)
				}
				return
			}
			if cfg.Port != tt.wantPort || cfg.Listen != tt.wantListen || cfg.APISecret != tt.apiSecret {
				t.Errorf("Load = %+v, want port %q listen %q secret %q", cfg, tt.wantPort, tt.wantListen, tt.apiSecret)
			}
		})
	}
}

func TestResolveAPISecret(t *testing.T) {
	dir := t.TempDir()
	write := func(name, content string) string {
		path := filepath.Join(dir, name)
		if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
		return path
	}

	tests := []struct {
		name         string
		secret, file string
		want         string
		wantErr      error
	}{
		{"secret only", "s3cret", "", "s3cret", nil},
		{"neither set", "", "", "", nil},
		{"file only", "", write("plain", "from-file"), "from-file", nil},
		{"trailing newline dropped", "", write("newline", "from-file\n"), "from-file", nil},
		{"trailing CRLF dropped", "", write("crlf", "from-file\r\n"), "from-file", nil},
		{"inner and leading spaces kept", "", write("spaces", " from file\n"), " from file", nil},
		{"both set", "s3cret", write("both", "from-file"), "", ErrConflictingAPISecret},
		{"missing file", "", filepath.Join(dir, "missing"), "", fs.ErrNotExist},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := ResolveAPISecret(tt.secret, tt.file)
			if !errors.Is(err, tt.wantErr) {
				t.Fatalf("ResolveAPISecret error = %v, want %v", err, tt.wantErr)
			}
			if got != tt.want {
				t.Errorf("ResolveAPISecret = %q, want %q", got, tt.want)
			}
		})
	}
}
