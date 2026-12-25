package main

import (
	"bytes"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestInstallGitHooks(t *testing.T) {
	root := t.TempDir()
	t.Chdir(root)

	if err := installGitHooks(); err == nil || !strings.Contains(err.Error(), "not in a git repository") {
		t.Errorf("installGitHooks outside a repository = %v", err)
	}

	if err := os.MkdirAll(filepath.Join(root, ".git"), 0o750); err != nil {
		t.Fatal(err)
	}
	if err := installGitHooks(); err != nil {
		t.Fatal(err)
	}
	hook := filepath.Join(root, ".git", "hooks", "pre-commit")
	info, err := os.Stat(hook)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm()&0o111 == 0 {
		t.Errorf("pre-commit hook is not executable: %v", info.Mode())
	}
	content, err := os.ReadFile(hook)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(string(content), "#!/bin/bash") || !strings.Contains(string(content), "gitleaks") {
		t.Errorf("hook content:\n%s", content)
	}
}

func TestVersionCommand(t *testing.T) {
	out := captureStdout(t, func() {
		rootCmd.SetOut(io.Discard)
		rootCmd.SetErr(io.Discard)
		rootCmd.SetArgs([]string{"version"})
		if err := rootCmd.Execute(); err != nil {
			t.Errorf("version: %v", err)
		}
	})
	if !strings.Contains(out, "GoatFlow CLI") || !strings.Contains(out, rootCmd.Version) {
		t.Errorf("version output = %q", out)
	}
}

func TestUnknownCommandFails(t *testing.T) {
	rootCmd.SetOut(io.Discard)
	rootCmd.SetErr(io.Discard)
	rootCmd.SetArgs([]string{"frobnicate"})
	if err := rootCmd.Execute(); err == nil {
		t.Error("unknown command: no error")
	}
}

func TestResetUserRequiresUsernameFlag(t *testing.T) {
	rootCmd.SetOut(io.Discard)
	rootCmd.SetErr(io.Discard)
	rootCmd.SetArgs([]string{"reset-user", "--password", "secret"})
	err := rootCmd.Execute()
	if err == nil || !strings.Contains(err.Error(), "username") {
		t.Errorf("reset-user without --username = %v", err)
	}
}

func setSynthFlags(rotate bool, output string, force, testDataOnly bool) func() {
	oldRotate, oldOutput, oldForce, oldTestData := rotateSecretsFlag, outputPathFlag, forceFlag, testDataOnlyFlag
	rotateSecretsFlag, outputPathFlag, forceFlag, testDataOnlyFlag = rotate, output, force, testDataOnly
	return func() {
		rotateSecretsFlag, outputPathFlag, forceFlag, testDataOnlyFlag = oldRotate, oldOutput, oldForce, oldTestData
	}
}

func TestRunSynthesizeTestDataOnly(t *testing.T) {
	root := t.TempDir()
	t.Chdir(root)
	defer setSynthFlags(false, ".env", false, true)()

	if err := runSynthesize(nil, nil); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(filepath.Join(root, "schema", "seed", "generated_test_data.postgres.sql"))
	if err != nil {
		t.Fatalf("test data SQL not generated: %v", err)
	}
	if len(data) == 0 {
		t.Error("test data SQL is empty")
	}
}

func TestRunSynthesizeCreatesEnv(t *testing.T) {
	root := t.TempDir()
	t.Chdir(root)
	defer setSynthFlags(false, ".env", false, false)()

	if err := runSynthesize(nil, nil); err != nil {
		t.Fatal(err)
	}
	env, err := os.ReadFile(filepath.Join(root, ".env"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(env), "APP_ENV=development") {
		t.Errorf(".env missing default keys:\n%s", env)
	}
	// A new .env also generates the test data.
	if _, err := os.Stat(filepath.Join(root, "schema", "seed", "generated_test_data.postgres.sql")); err != nil {
		t.Errorf("test data not generated: %v", err)
	}

	// Without --force an existing .env is left alone.
	before, err := os.ReadFile(filepath.Join(root, ".env"))
	if err != nil {
		t.Fatal(err)
	}
	if err := runSynthesize(nil, nil); err != nil {
		t.Fatal(err)
	}
	after, err := os.ReadFile(filepath.Join(root, ".env"))
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(before, after) {
		t.Error("an existing .env was overwritten without --force")
	}
}

func TestRunSynthesizeRotateSecrets(t *testing.T) {
	root := t.TempDir()
	t.Chdir(root)
	defer setSynthFlags(true, ".env", false, false)()
	if err := os.WriteFile(filepath.Join(root, ".env"), []byte("APP_ENV=development\nAPP_PORT=9999\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	if err := runSynthesize(nil, nil); err != nil {
		t.Fatal(err)
	}
	env, err := os.ReadFile(filepath.Join(root, ".env"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(env), "APP_PORT=9999") {
		t.Errorf("rotate dropped the existing APP_PORT:\n%s", env)
	}
	backups, err := filepath.Glob(filepath.Join(root, ".env.backup.*"))
	if err != nil {
		t.Fatal(err)
	}
	if len(backups) != 1 {
		t.Errorf("backups = %v, want one .env.backup.*", backups)
	}
}

func TestResetUserRequiresPasswordEnv(t *testing.T) {
	// The driver is pinned so the test does not depend on the ambient
	// DB_DRIVER/TEST_DB_DRIVER, and every password source is empty.
	t.Setenv("DB_DRIVER", "postgres")
	t.Setenv("TEST_DB_DRIVER", "postgres")
	t.Setenv("DB_PGSQL_PASSWORD", "")
	t.Setenv("PGPASSWORD", "")

	err := runResetUser(nil, nil)
	if err == nil || !strings.Contains(err.Error(), "database password environment variable is required") {
		t.Errorf("runResetUser without a password = %v", err)
	}
}

// captureStdout runs fn with os.Stdout redirected to a pipe and returns what
// it printed.
func captureStdout(t *testing.T, fn func()) string {
	t.Helper()
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	old := os.Stdout
	os.Stdout = w
	done := make(chan string)
	go func() {
		var buf bytes.Buffer
		_, _ = buf.ReadFrom(r)
		done <- buf.String()
	}()
	fn()
	_ = w.Close()
	os.Stdout = old
	return <-done
}
