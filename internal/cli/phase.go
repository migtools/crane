package cli

import (
	"fmt"
	"io"
	"time"
)

type PhaseTracker struct {
	w        io.Writer
	total    int
	current  int
	name     string
	runStart time.Time
}

func NewPhaseTracker(w io.Writer, totalPhases int) *PhaseTracker {
	return &PhaseTracker{
		w:        w,
		total:    totalPhases,
		runStart: time.Now(),
	}
}

func (p *PhaseTracker) Start(name string) {
	p.current++
	p.name = name
	fmt.Fprintf(p.w, "[%d/%d] %s ...", p.current, p.total, name)
}

func (p *PhaseTracker) End(status string, detail string) {
	if detail != "" {
		fmt.Fprintf(p.w, " %s  %s\n", status, detail)
	} else {
		fmt.Fprintf(p.w, " %s\n", status)
	}
}

// Complete advances to the next phase and writes its finished result in one line.
func (p *PhaseTracker) Complete(name, result string) {
	p.current++
	fmt.Fprintf(p.w, "[%d/%d] %s ... %s\n", p.current, p.total, name, result)
}

func (p *PhaseTracker) Fail(err error, msg string) error {
	p.End("FAILED", "")
	fmt.Fprintf(p.w, "  error: %v\n", err)
	return fmt.Errorf("%s: %w", msg, err)
}

func (p *PhaseTracker) Elapsed() time.Duration {
	return time.Since(p.runStart)
}
