package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"

	"github.com/wamra/session-index/internal/vecmap"
)

// cmdVectors prints a sample of the stored chunk vectors reduced by a
// principal component analysis (vectors/1), the data behind the dashboard's
// map. It only reads the archive; the projection basis is cached in a file
// beside it so `search --explain` can place a query in the same space.
func cmdVectors(args []string, out, errw io.Writer) int {
	fs := newFlags("vectors", errw)
	_ = fs.Bool("json", true, "print the vectors/1 JSON (the only output form)")
	limit := fs.Int("limit", vecmap.DefaultLimit, fmt.Sprintf("points to export, an evenly spread sample when the archive has more (1-%d)", vecmap.MaxLimit))
	dims := fs.Int("dims", vecmap.DefaultOutDims, fmt.Sprintf("output dimensions (1-%d)", vecmap.MaxOutDims))
	if pos, err := parseInterspersed(fs, args); err != nil {
		return 2
	} else if len(pos) > 0 {
		fmt.Fprintln(errw, "vectors: takes no arguments")
		return 2
	}
	if *limit < 1 || *limit > vecmap.MaxLimit {
		fmt.Fprintf(errw, "vectors: --limit must be 1 to %d\n", vecmap.MaxLimit)
		return 2
	}
	if *dims < 1 || *dims > vecmap.MaxOutDims {
		fmt.Fprintf(errw, "vectors: --dims must be 1 to %d\n", vecmap.MaxOutDims)
		return 2
	}
	st, err := openReadOnly("vectors", errw)
	if err != nil {
		fmt.Fprintf(errw, "open archive: %v\n", err)
		return 1
	}
	defer st.Close()
	ctx := context.Background()
	fp, _ := scalar(ctx, st.DB(), `SELECT value FROM meta WHERE key='embedder_fingerprint'`)
	doc, err := vecmap.Export(ctx, st, fp, vecmap.Opts{Limit: *limit, OutDims: *dims, DBPath: st.Path(),
		Warn: func(m string) { fmt.Fprintf(errw, "vectors: warning: %s\n", m) }})
	if err != nil {
		if errors.Is(err, context.Canceled) {
			return exitInterrupted
		}
		fmt.Fprintf(errw, "vectors: %v\n", err)
		return 1
	}
	enc := json.NewEncoder(out)
	if err := enc.Encode(doc); err != nil {
		fmt.Fprintf(errw, "vectors: %v\n", err)
		return 1
	}
	return 0
}
