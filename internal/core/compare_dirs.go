// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

package core

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"sync"

	"github.com/cenvero/fleet/pkg/proto"
)

// Place is a folder of a server, or of this computer when Server is "".
type Place struct {
	Server string
	Path   string
}

// ComparedEntry is a file or folder that CompareDirs found.
type ComparedEntry struct {
	Path   string `json:"path"`
	Folder bool   `json:"folder,omitempty"`
	// Bytes is the size of a file, or of all files in a folder that exists on
	// one side only, and Files is their number.
	Bytes int64 `json:"bytes"`
	Files int   `json:"files,omitempty"`
}

// DifferentEntry is a file whose two copies are not the same.
type DifferentEntry struct {
	Path string `json:"path"`
	// FolderA and FolderB say that it is a folder on that side and a file on the
	// other.
	FolderA bool  `json:"folder_a,omitempty"`
	FolderB bool  `json:"folder_b,omitempty"`
	BytesA  int64 `json:"bytes_a"`
	BytesB  int64 `json:"bytes_b"`
}

// ComparedCounts are the numbers of all entries, also of those left out.
type ComparedCounts struct {
	OnlyA     int `json:"only_a"`
	OnlyB     int `json:"only_b"`
	Different int `json:"different"`
	Same      int `json:"same"`
	Unsure    int `json:"unsure"`
}

// DirComparison is what two folders have in common and what not.
type DirComparison struct {
	OnlyA     []ComparedEntry  `json:"only_a"`
	OnlyB     []ComparedEntry  `json:"only_b"`
	Different []DifferentEntry `json:"different"`
	Same      []ComparedEntry  `json:"same"`
	// Unsure are files of the same size whose content could not be compared, or
	// not in time.
	Unsure []ComparedEntry `json:"unsure"`
	Counts ComparedCounts  `json:"counts"`
	// More says that not all entries are listed.
	More bool `json:"more"`
	// Skipped counts links, .git folders and names that cannot be compared.
	Skipped int `json:"skipped"`
}

// CompareDirs compares two folders by the names, the sizes and the content of
// their files. It lists at most limit entries, what is the same last. When ctx
// ends while contents are compared, the rest is unsure.
func (a *App) CompareDirs(ctx context.Context, x, y Place, limit int) (DirComparison, error) {
	var scans [2]syncScan
	var errs [2]error
	done := make(chan struct{})
	go func() {
		defer close(done)
		ForEachLimit(2, 2, func(i int) { scans[i], errs[i] = a.scanPlace([]Place{x, y}[i]) })
	}()
	select {
	case <-done:
	case <-ctx.Done():
		return DirComparison{}, errors.New("the folders are too large to be compared in time")
	}
	if err := errors.Join(errs[:]...); err != nil {
		return DirComparison{}, err
	}
	inA, inB := scans[0].entries, scans[1].entries
	out := DirComparison{OnlyA: onlyOn(inA, inB), OnlyB: onlyOn(inB, inA), Different: []DifferentEntry{}, Same: []ComparedEntry{}, Unsure: []ComparedEntry{},
		Skipped: len(scans[0].skipped) + len(scans[1].skipped)}
	var look []string // the same size, so the content decides
	for _, rel := range sortedMetaKeys(inA, false) {
		one, both := inA[rel], inB[rel]
		if _, ok := inB[rel]; !ok {
			continue
		}
		switch {
		case one.isDir() && both.isDir():
		case one.isDir() || both.isDir() || one.size != both.size:
			out.Different = append(out.Different, DifferentEntry{Path: rel, FolderA: one.isDir(), FolderB: both.isDir(), BytesA: one.size, BytesB: both.size})
		case one.size == 0:
			out.Same = append(out.Same, ComparedEntry{Path: rel})
		default:
			look = append(look, rel)
		}
	}
	// The small ones first, so that as many as possible are done in time.
	slices.SortStableFunc(look, func(p, q string) int { return int(min(max(inA[p].size-inA[q].size, -1), 1)) })
	var mu sync.Mutex
	ForEachLimit(len(look), dirTransferConcurrency, func(i int) {
		rel, size := look[i], inA[look[i]].size
		same, err := false, ctx.Err()
		if err == nil {
			same, err = a.samePlaceContent(ctx, x, y, rel, size)
		}
		mu.Lock()
		defer mu.Unlock()
		switch {
		case err != nil:
			out.Unsure = append(out.Unsure, ComparedEntry{Path: rel, Bytes: size})
		case same:
			out.Same = append(out.Same, ComparedEntry{Path: rel, Bytes: size})
		default:
			out.Different = append(out.Different, DifferentEntry{Path: rel, BytesA: size, BytesB: size})
		}
	})
	slices.SortFunc(out.Different, func(p, q DifferentEntry) int { return strings.Compare(p.Path, q.Path) })
	for _, list := range [][]ComparedEntry{out.Same, out.Unsure} {
		slices.SortFunc(list, func(p, q ComparedEntry) int { return strings.Compare(p.Path, q.Path) })
	}
	out.Counts = ComparedCounts{OnlyA: len(out.OnlyA), OnlyB: len(out.OnlyB), Different: len(out.Different), Same: len(out.Same), Unsure: len(out.Unsure)}
	out.Different = firstOf(out.Different, &limit, &out.More)
	out.OnlyA = firstOf(out.OnlyA, &limit, &out.More)
	out.OnlyB = firstOf(out.OnlyB, &limit, &out.More)
	out.Unsure = firstOf(out.Unsure, &limit, &out.More)
	out.Same = firstOf(out.Same, &limit, &out.More)
	return out, nil
}

func firstOf[T any](list []T, room *int, more *bool) []T {
	if len(list) > *room {
		list, *more = list[:*room], true
	}
	*room -= len(list)
	return list
}

// onlyOn lists what is in one tree and not in the other. A folder that is
// missing there stands for everything in it.
func onlyOn(here, there map[string]fileMeta) []ComparedEntry {
	out := []ComparedEntry{}
	at := map[string]int{}                            // of each folder that is listed
	for _, rel := range sortedMetaKeys(here, false) { // folders before what is in them
		if _, ok := there[rel]; ok {
			continue
		}
		meta, inside := here[rel], false
		for dir := path.Dir(rel); dir != "."; dir = path.Dir(dir) {
			if i, ok := at[dir]; ok {
				if inside = true; !meta.isDir() {
					out[i].Files++
					out[i].Bytes += meta.size
				}
				break
			}
		}
		// What is in a folder that is a file on the other side shows there.
		if inside || underFile(there, rel) {
			continue
		}
		if meta.isDir() {
			at[rel] = len(out)
		}
		out = append(out, ComparedEntry{Path: rel, Folder: meta.isDir(), Bytes: meta.size})
	}
	slices.SortFunc(out, func(p, q ComparedEntry) int { return strings.Compare(p.Path, q.Path) })
	return out
}

func underFile(tree map[string]fileMeta, rel string) bool {
	for dir := path.Dir(rel); dir != "."; dir = path.Dir(dir) {
		if meta, ok := tree[dir]; ok {
			return !meta.isDir()
		}
	}
	return false
}

func (a *App) scanPlace(p Place) (syncScan, error) {
	if p.Server != "" {
		return a.scanRemoteForSync(p.Server, p.Path)
	}
	return scanLocalTree(p.Path, true)
}

// samePlaceContent compares a file of that size on both sides, piece by piece.
func (a *App) samePlaceContent(ctx context.Context, x, y Place, rel string, size int64) (bool, error) {
	chunks := buildChunks(size, proto.MaxRawChunkBytes)
	for start := 0; start < len(chunks); start += syncProbeBatch {
		if err := ctx.Err(); err != nil {
			return false, err
		}
		batch := chunks[start:min(start+syncProbeBatch, len(chunks))]
		one, err := a.placeSums(x, rel, size, batch)
		if err != nil {
			return false, err
		}
		other, err := a.placeSums(y, rel, size, batch)
		if err != nil {
			return false, err
		}
		if !slices.Equal(one, other) {
			return false, nil
		}
	}
	return true, nil
}

// placeSums returns the SHA-256 of pieces of a file.
func (a *App) placeSums(p Place, rel string, size int64, chunks []chunkSpec) ([]string, error) {
	sums := make([]string, len(chunks))
	if p.Server == "" {
		root, err := os.OpenRoot(p.Path)
		if err != nil {
			return nil, err
		}
		defer root.Close()
		f, err := root.Open(filepath.FromSlash(rel))
		if err != nil {
			return nil, err
		}
		defer f.Close()
		if info, err := f.Stat(); err != nil || !info.Mode().IsRegular() || info.Size() != size {
			return nil, fmt.Errorf("%s changed while it was compared", rel)
		}
		idx := make([]int, len(chunks))
		for i := range idx {
			idx[i] = i
		}
		for i, sum := range hashFileChunks(f, chunks, idx) {
			sums[i] = sum
		}
	} else {
		server, err := a.GetServer(p.Server)
		if err != nil {
			return nil, err
		}
		ranges := make([]proto.FileRange, len(chunks))
		for i, c := range chunks {
			ranges[i] = proto.FileRange{Offset: c.offset, Length: c.length}
		}
		res, err := decodeResult[proto.FileProbeResult](a.callRPC(server, proto.Envelope{Action: proto.ActionFileProbe,
			Payload: proto.FileProbePayload{Path: TargetPathStyleForServer(server).Join(p.Path, rel), Ranges: ranges}}))
		if err != nil {
			return nil, err
		}
		if !res.Exists || res.CurrentSize != size {
			return nil, fmt.Errorf("%s changed while it was compared", rel)
		}
		for _, rc := range res.RangeChecksums {
			if i := slices.Index(chunks, chunkSpec{offset: rc.Offset, length: rc.Length}); i >= 0 {
				sums[i] = rc.SHA256
			}
		}
	}
	if slices.Contains(sums, "") {
		return nil, fmt.Errorf("%s could not be read whole", rel)
	}
	return sums, nil
}
