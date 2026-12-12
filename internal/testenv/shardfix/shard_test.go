// Package shardfix is the small package the sharding checks re-exec.
// A normal run passes. EG_SHARD_FAIL=1 makes TestShardFail fail, and
// EG_TEST_SHARD_PROBE records the process id of each top-level test.
package shardfix

import (
	"os"
	"path/filepath"
	"strconv"
	"testing"

	"github.com/extsoft/elegant-git/internal/testenv"
)

func TestMain(m *testing.M) {
	testenv.Main(m, testenv.Shards(8))
}

func note(t *testing.T) {
	t.Helper()
	dir := os.Getenv("EG_TEST_SHARD_PROBE")
	if dir == "" {
		return
	}
	path := filepath.Join(dir, t.Name())
	if err := os.WriteFile(path, []byte(strconv.Itoa(os.Getpid())), 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestShardA(t *testing.T) {
	note(t)
	t.Run("nested", func(t *testing.T) {})
}

func TestShardB(t *testing.T) {
	note(t)
}

func TestShardC(t *testing.T) {
	note(t)
}

func TestShardFail(t *testing.T) {
	note(t)
	if os.Getenv("EG_SHARD_FAIL") == "1" {
		t.Fatal("shard-fail-marker")
	}
}
