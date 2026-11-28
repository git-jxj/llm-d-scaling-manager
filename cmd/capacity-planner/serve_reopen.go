package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"io"
	"os"
	"strconv"
	"strings"

	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/whatifapi"
)

// SourceVersion names the bytes a recording source reads now, without
// resolving it (whatifapi.SourceIdentifier): the file the name gives, by its
// identity, size and modification time, and the SHA-256 of its bytes as they
// lie on disk. The server answers a reopen from what the same request on the
// same version resolved to, and resolves again once any of them moves. A
// Prometheus source has no version (its window moves with the clock), and a
// source this cannot name, or a file that changed while it was hashed, is
// none either: the request is then resolved, and refused, as before.
func (s *servedSources) SourceVersion(_ context.Context, req whatifapi.InputsRequest) (string, bool) {
	if req.Source == nil || req.Source.Kind != whatifapi.SourceRecording {
		return "", false
	}
	path, release, err := s.recordingPath(*req.Source)
	if err != nil {
		return "", false
	}
	if release != nil {
		defer release()
	}
	f, err := os.OpenFile(path, os.O_RDONLY|openNonBlock, 0)
	if err != nil {
		return "", false
	}
	defer func() { _ = f.Close() }()
	before, err := f.Stat()
	if err != nil || !before.Mode().IsRegular() {
		return "", false
	}
	h := sha256.New()
	if _, err := io.Copy(h, io.NewSectionReader(f, 0, before.Size())); err != nil {
		return "", false
	}
	// The bytes hashed are the version only if the file still is the one
	// opened, as it was, under its name (recordingSource.unchanged).
	now, err := f.Stat()
	if err != nil || !sameVersion(before, now) {
		return "", false
	}
	if at, err := os.Stat(path); err != nil || !os.SameFile(before, at) || !sameVersion(before, at) {
		return "", false
	}
	return strings.Join([]string{path, fileIdentity(before), strconv.FormatInt(before.Size(), 10),
		strconv.FormatInt(before.ModTime().UnixNano(), 10), hex.EncodeToString(h.Sum(nil))}, "\x00"), true
}
