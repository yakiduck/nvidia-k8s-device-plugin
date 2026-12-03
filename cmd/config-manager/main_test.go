/**
# Copyright (c) NVIDIA CORPORATION.  All rights reserved.
#
# Licensed under the Apache License, Version 2.0 (the "License");
# you may not use this file except in compliance with the License.
# You may obtain a copy of the License at
#
#     http://www.apache.org/licenses/LICENSE-2.0
#
# Unless required by applicable law or agreed to in writing, software
# distributed under the License is distributed on an "AS IS" BASIS,
# WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
# See the License for the specific language governing permissions and
# limitations under the License.
**/

package main

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	cli "github.com/urfave/cli/v2"
)

func newTestFlags(srcdir, dst string) *Flags {
	return &Flags{
		ConfigFileSrcdir: srcdir,
		ConfigFileDst:    dst,
	}
}

func newSymlinkTestFixture(t *testing.T) (string, *Flags) {
	srcdir := t.TempDir()
	dst := filepath.Join(t.TempDir(), "config.yaml")
	return srcdir, newTestFlags(srcdir, dst)
}

func TestUpdateSymlinkDanglingDestination(t *testing.T) {
	t.Run("create dangling symlink", func(t *testing.T) {
		srcdir, f := newSymlinkTestFixture(t)

		changed, err := updateSymlink("missing-config", f)
		require.NoError(t, err)
		require.True(t, changed)

		link, err := os.Readlink(f.ConfigFileDst)
		require.NoError(t, err)
		require.Equal(t, filepath.Join(srcdir, "missing-config"), link)
	})

	t.Run("dangling symlink already pointing at config is a no operation", func(t *testing.T) {
		srcdir, f := newSymlinkTestFixture(t)

		_, err := updateSymlink("missing-config", f)
		require.NoError(t, err)

		changed, err := updateSymlink("missing-config", f)
		require.NoError(t, err)
		require.False(t, changed)

		link, err := os.Readlink(f.ConfigFileDst)
		require.NoError(t, err)
		require.Equal(t, filepath.Join(srcdir, "missing-config"), link)
	})
}

func TestUpdateConfigNameDelayedProjection(t *testing.T) {
	for _, initiallyEmpty := range []bool{false, true} {
		t.Run(fmt.Sprintf("initially empty=%v", initiallyEmpty), func(t *testing.T) {
			srcdir, f := newSymlinkTestFixture(t)
			if !initiallyEmpty {
				require.NoError(t, os.WriteFile(filepath.Join(srcdir, "old-config"), nil, 0600))
			}

			type result struct {
				config string
				err    error
			}
			done := make(chan result, 1)
			go func() {
				config, err := updateConfigName("new-config", f)
				done <- result{config, err}
			}()

			select {
			case result := <-done:
				t.Fatalf("returned before config projection: %+v", result)
			case <-time.After(25 * time.Millisecond):
			}

			// Model kubelet's atomic writer: publish ..data before creating the
			// user-visible symlink for the newly added ConfigMap key.
			require.NoError(t, os.Mkdir(filepath.Join(srcdir, "..new-data"), 0700))
			require.NoError(t, os.WriteFile(filepath.Join(srcdir, "..new-data", "new-config"), nil, 0600))
			require.NoError(t, os.Symlink("..new-data", filepath.Join(srcdir, "..data_tmp")))
			require.NoError(t, os.Rename(filepath.Join(srcdir, "..data_tmp"), filepath.Join(srcdir, "..data")))
			select {
			case result := <-done:
				t.Fatalf("returned before key symlink appeared: %+v", result)
			case <-time.After(25 * time.Millisecond):
			}
			require.NoError(t, os.Symlink("..data/new-config", filepath.Join(srcdir, "new-config")))

			select {
			case result := <-done:
				require.NoError(t, result.err)
				require.Equal(t, "new-config", result.config)
			case <-time.After(5 * time.Second):
				t.Fatal("config projection was not detected")
			}
		})
	}
}

func TestWaitForConfig(t *testing.T) {
	t.Run("config published before watch registration", func(t *testing.T) {
		srcdir, f := newSymlinkTestFixture(t)
		require.NoError(t, os.WriteFile(filepath.Join(srcdir, "new-config"), nil, 0600))
		require.NoError(t, waitForConfig("new-config", f, time.Second))
	})

	t.Run("missing config times out", func(t *testing.T) {
		_, f := newSymlinkTestFixture(t)
		err := waitForConfig("missing-config", f, 20*time.Millisecond)
		require.ErrorContains(t, err, "timed out waiting for config missing-config")
	})

	t.Run("missing directory", func(t *testing.T) {
		srcdir, f := newSymlinkTestFixture(t)
		f.ConfigFileSrcdir = filepath.Join(srcdir, "missing")
		require.ErrorContains(t, waitForConfig("new-config", f, time.Second), "error watching config directory")
	})
}

func TestUpdateConfigNameSelection(t *testing.T) {
	testCases := []struct {
		name      string
		files     []string
		config    string
		defaultTo string
		fallbacks []string
		want      string
		wantError string
	}{
		{name: "explicit config", files: []string{"chosen", "other"}, config: "chosen", want: "chosen"},
		{name: "default config", files: []string{"chosen"}, defaultTo: "chosen", want: "chosen"},
		{name: "named fallback", files: []string{"default", "other"}, fallbacks: []string{FallbackStrategyNamedConfig}, want: "default"},
		{name: "single fallback", files: []string{"chosen"}, fallbacks: []string{FallbackStrategySingleConfig}, want: "chosen"},
		{name: "empty fallback", files: []string{"other"}, fallbacks: []string{FallbackStrategyEmptyConfig}},
		{name: "empty directory without explicit config", wantError: "no configuration files available"},
		{name: "failed fallbacks", files: []string{"one", "two"}, fallbacks: []string{FallbackStrategySingleConfig}, wantError: "all fallbacks failed"},
	}
	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			srcdir, f := newSymlinkTestFixture(t)
			for _, name := range tc.files {
				require.NoError(t, os.WriteFile(filepath.Join(srcdir, name), nil, 0600))
			}
			f.DefaultConfig = tc.defaultTo
			f.FallbackStrategies = *cli.NewStringSlice(tc.fallbacks...)
			config, err := updateConfigName(tc.config, f)
			if tc.wantError != "" {
				require.ErrorContains(t, err, tc.wantError)
				return
			}
			require.NoError(t, err)
			require.Equal(t, tc.want, config)
		})
	}
}
