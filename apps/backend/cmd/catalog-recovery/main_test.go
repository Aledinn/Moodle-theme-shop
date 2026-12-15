package main

import (
	"context"
	"errors"
	"net"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestBackupDeadlineBoundsStalledStartup(t *testing.T) {
	for _, connectTimeout := range []string{"0", "5"} {
		t.Run("connect_timeout="+connectTimeout, func(t *testing.T) {
			// The listening socket completes TCP connects without answering the
			// PostgreSQL startup message.
			listener, err := net.Listen("tcp4", "127.0.0.1:0")
			if err != nil {
				t.Fatal(err)
			}
			defer listener.Close()
			t.Setenv("SHOP_BACKUP_SOURCE_DSN",
				"postgresql://root@"+listener.Addr().String()+"/mydb?sslmode=disable&connect_timeout="+connectTimeout)
			path := filepath.Join(t.TempDir(), "backup.json")
			result := make(chan error, 1)
			go func() { result <- run([]string{"backup", "--file", path, "--timeout", "200ms"}) }()
			select {
			case err := <-result:
				if !errors.Is(err, context.DeadlineExceeded) {
					t.Fatalf("want backup operation deadline; got %v", err)
				}
			case <-time.After(2 * time.Second):
				t.Fatal("backup blocked past the operation deadline")
			}
			if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("failed backup unexpectedly published an artifact: %v", err)
			}
		})
	}
}
