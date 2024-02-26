package aggregate

import (
	"errors"

	"github.com/xavier34s/QuarryDB/v2/query"
)

// atPath prefixes seg onto a *query.ParseError's Path as the pipeline
// parser's recursive descent unwinds — same contract as the query package's
// unexported twin: root-to-leaf path, in-place mutation safe because every
// ParseError is freshly allocated at its failure site, other error types pass
// through unchanged.
func atPath(err error, seg string) error {
	var pe *query.ParseError
	if errors.As(err, &pe) {
		if pe.Path == "" {
			pe.Path = seg
		} else {
			pe.Path = seg + "." + pe.Path
