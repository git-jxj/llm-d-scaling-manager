package main

import (
	"io"
	"net/http"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/whatifapi"
)

// A reopen of a recording file that has not changed is a lookup: no pass
// over the file, and the same bytes. A file rewritten since, with the same
// bytes and a new modification time, with other bytes, or replaced by a
// rename, is read again, and answered as a fresh server answers it. Before,
// every open replayed the recording: 1-4 s on a lab recording, 7 minutes on
// a production-sized day.
func TestServeReopenIsALookup(t *testing.T) {
	gz, err := os.ReadFile(olsSweep)
	require.NoError(t, err)
	plain, err := gunzipped(gz)
	require.NoError(t, err)
	dir := t.TempDir()
	path := filepath.Join(dir, "rec.jsonl.gz")
	require.NoError(t, os.WriteFile(path, gz, 0o644))
	passes := 0
	src := &servedSources{recordings: dir, warn: io.Discard, onPass: func(int) { passes++ }}
	h := whatifapi.New(whatifapi.Config{Resolver: src, WhatifSchema: "schema-v3"}).Handler()
	req := whatifapi.InputsRequest{Model: "model-02", Source: &whatifapi.SourceRequest{Kind: whatifapi.SourceRecording, Name: "rec.jsonl.gz"}}
	open := func() (int, string) {
		t.Helper()
		passes = 0
		code, body := apiPost(t, h, "/v1/inputs", req)
		require.Equal(t, http.StatusOK, code, "%s", body)
		return passes, string(body)
	}
	fresh := func() string {
		t.Helper()
		f := whatifapi.New(whatifapi.Config{Resolver: &servedSources{recordings: dir, warn: io.Discard}, WhatifSchema: "schema-v3"}).Handler()
		code, body := apiPost(t, f, "/v1/inputs", req)
		require.Equal(t, http.StatusOK, code, "%s", body)
		return string(body)
	}
	n, first := open()
	require.Positive(t, n, "the first open read no pass")
	n, again := open()
	assert.Zero(t, n, "the reopen of an unchanged file read it again")
	assert.Equal(t, first, again, "the reopen answered other bytes")

	later := time.Now().Add(time.Hour)
	for name, rewrite := range map[string]func(){
		"same bytes, new time": func() {
			require.NoError(t, os.WriteFile(path, gz, 0o644))
			require.NoError(t, os.Chtimes(path, later, later))
		},
		"other bytes": func() { require.NoError(t, os.WriteFile(path, plain, 0o644)) },
		"replaced by a rename": func() {
			fi, err := os.Stat(path)
			require.NoError(t, err)
			next := path + ".next"
			b, err := os.ReadFile(path)
			require.NoError(t, err)
			require.NoError(t, os.WriteFile(next, b, 0o644))
			require.NoError(t, os.Chtimes(next, fi.ModTime(), fi.ModTime()))
			require.NoError(t, os.Rename(next, path))
		},
	} {
		t.Run(name, func(t *testing.T) {
			rewrite()
			n, body := open()
			assert.Positive(t, n, "a rewritten file was answered from the version before")
			assert.Equal(t, fresh(), body, "the file as it now is")
			n, _ = open()
			assert.Zero(t, n, "the reopen of the rewritten file read it again")
		})
	}
}
