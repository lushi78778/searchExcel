package app_test

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/lushi78778/searchExcel/src/app"
)

func TestDiagnosticFileRecordsUnhandledPanic(t *testing.T) {
	const child = "SEARCH_EXCEL_TEST_DIAGNOSTIC_PANIC"
	if os.Getenv(child) == "1" {
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		if err := app.Run(ctx, "config.yaml", "diagnostic-test", "test"); err != nil {
			t.Fatal(err)
		}
		panic("diagnostic test crash")
	}
	executable, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	work := t.TempDir()
	if err := os.WriteFile(filepath.Join(work, "config.yaml"), []byte("server:\n  port: '0'\n"), 0600); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, executable, "-test.run=^TestDiagnosticFileRecordsUnhandledPanic$")
	cmd.Dir = work
	cmd.Env = append(cmd.Environ(), child+"=1", "CI=1")
	output, err := cmd.CombinedOutput()
	var exit *exec.ExitError
	if !errors.As(err, &exit) || exit.ExitCode() != 2 {
		t.Fatalf("expected a panic exit: %v\n%s", err, output)
	}
	files, err := filepath.Glob(filepath.Join(cmd.Dir, "logs", "searchExcel-*.log"))
	if err != nil || len(files) != 1 {
		t.Fatalf("expected one diagnostic file: %v %v\n%s", files, err, output)
	}
	data, err := os.ReadFile(files[0])
	if err != nil || !strings.Contains(string(data), "版本=diagnostic-test") || !strings.Contains(string(data), "panic: diagnostic test crash") {
		t.Fatalf("missing application or panic output: %q (%v)", data, err)
	}
}
