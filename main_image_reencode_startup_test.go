package main

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"testing"
	"time"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/model"
	"github.com/stretchr/testify/require"
)

func TestImageEncoderConcurrencyAtStartup(t *testing.T) {
	if expected := os.Getenv("TEST_IMAGE_ENCODER_STARTUP_LIMIT"); expected != "" {
		limit, err := strconv.Atoi(expected)
		require.NoError(t, err)
		require.NoError(t, InitResources())
		ctx, cancel := context.WithTimeout(context.Background(), time.Second)
		defer cancel()
		for i := 0; i < limit; i++ {
			require.NoError(t, common.ImageEncoders.Acquire(ctx))
			defer common.ImageEncoders.Release()
		}
		wait, stop := context.WithTimeout(context.Background(), 25*time.Millisecond)
		defer stop()
		require.ErrorIs(t, common.ImageEncoders.Acquire(wait), context.DeadlineExceeded)
		if limit == 7 {
			var rows int64
			require.NoError(t, model.DB.Model(&model.Option{}).Where(&model.Option{Key: "performance_setting.image_reencode_concurrency"}).Count(&rows).Error)
			require.Zero(t, rows)
			require.NoError(t, model.DB.Create(&model.Option{Key: "performance_setting.image_reencode_concurrency", Value: "2"}).Error)
		}
		return
	}

	dir := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(dir, ".env"), []byte("IMAGE_REENCODE_CONCURRENCY=7\n"), 0600))
	exe, err := os.Executable()
	require.NoError(t, err)
	// Boot twice on the same private SQLite database, first empty, then with a saved limit.
	for _, expected := range []string{"7", "2"} {
		cmd := exec.Command(exe, "-test.run=^TestImageEncoderConcurrencyAtStartup$")
		cmd.Dir = dir
		cmd.Env = []string{"TEST_IMAGE_ENCODER_STARTUP_LIMIT=" + expected, "SQLITE_PATH=" + filepath.Join(dir, "test.db")}
		for _, key := range []string{"SystemRoot", "PATH", "TMP", "TEMP", "TMPDIR"} {
			if value, ok := os.LookupEnv(key); ok {
				cmd.Env = append(cmd.Env, key+"="+value)
			}
		}
		output, err := cmd.CombinedOutput()
		require.NoError(t, err, "%s", output)
	}
}
