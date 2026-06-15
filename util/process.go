// Package util provides generic data structures and utilities shared across tools.
package util

import (
	"fmt"
	"os"
	"strings"
	"sync"
	"time"
)

const (
	emaAlpha        = 0.15
	refreshInterval = 200 * time.Millisecond
	barLen          = 50
)

// UpdateFunc is called by workers to report progress.
type UpdateFunc func(current, total int, status string)

// Step is a 0-indexed position into a ProgressSteps label list.
type Step int

// ProgressSteps drives an UpdateFunc through a fixed list of step labels.
// Callers declare the labels once and call Set with the step they're entering.
type ProgressSteps struct {
	progress UpdateFunc
	labels   []string
}

// NewProgressSteps binds progress to a label list. Indices into labels are Steps;
// the conventional final label is "" to mark "done" (the bar clears its status
// when current == total).
func NewProgressSteps(progress UpdateFunc, labels []string) *ProgressSteps {
	return &ProgressSteps{progress: progress, labels: labels}
}

// Set reports that step `s` is now in progress. Out-of-range Steps are no-ops.
func (sp *ProgressSteps) Set(s Step) {
	i := int(s)
	if i < 0 || i >= len(sp.labels) {
		return
	}
	sp.progress(i+1, len(sp.labels), sp.labels[i])
}

// DefineSteps assigns sequential Step indices to a caller-owned namespace struct
// and returns the matching label slice. The build callback receives a `next`
// function: each call registers a label and returns its Step. Use named struct
// fields so each step gets both an index and a scoped name in one declaration.
func DefineSteps[T any](build func(next func(label string) Step) T) (T, []string) {
	var labels []string
	next := func(label string) Step {
		i := Step(len(labels))
		labels = append(labels, label)
		return i
	}
	return build(next), labels
}

func isatty() bool {
	stat, err := os.Stdout.Stat()
	if err != nil {
		return false
	}
	return stat.Mode()&os.ModeCharDevice != 0
}

// updateSmoothed updates a running EMA estimate of remaining seconds.
// A negative value means "not yet started"; the first real sample initialises it.
func updateSmoothed(smoothed *float64, raw float64) {
	if *smoothed < 0 {
		*smoothed = raw
	} else {
		*smoothed = emaAlpha*raw + (1-emaAlpha)**smoothed
	}
}

func fmtDuration(d time.Duration) string {
	s := int(d.Seconds())
	if s < 0 {
		s = 0
	}
	h := s / 3600
	if h > 99 {
		h = 99
	}
	m := (s % 3600) / 60
	sec := s % 60
	if h > 0 {
		return fmt.Sprintf("%02d:%02d:%02d", h, m, sec)
	}
	return fmt.Sprintf("%02d:%02d", m, sec)
}

func formatBarLine(label string, iteration, total int, elapsed time.Duration, remaining *float64, done, errored bool, status string) string {
	elapsedStr := fmtDuration(elapsed)
	statusSuffix := ""
	if status != "" {
		statusSuffix = "  " + status
	}

	if total == 0 {
		state := "waiting"
		if errored {
			state = "error"
		}
		return fmt.Sprintf("%-20s |%s| %s%s",
			label, strings.Repeat("─", barLen), state, statusSuffix)
	}

	fillRatio := float64(iteration) / float64(total)
	if fillRatio > 1 {
		fillRatio = 1
	}
	filled := int(float64(barLen) * fillRatio)
	bar := strings.Repeat("█", filled) + strings.Repeat("─", barLen-filled)
	percent := fmt.Sprintf("%.1f", 100*fillRatio)
	digitWidth := len(fmt.Sprintf("%d", total))

	var timeStr string
	switch {
	case errored:
		timeStr = fmt.Sprintf(" [%s error]", elapsedStr)
	case done:
		timeStr = fmt.Sprintf(" [%s done]", elapsedStr)
	case remaining != nil:
		timeStr = fmt.Sprintf(" [%s remaining]", fmtDuration(time.Duration(*remaining*float64(time.Second))))
	}

	return fmt.Sprintf("%-20s |%s| %5s%% (%*d/%*d)%s%s",
		label, bar, percent, digitWidth, iteration, digitWidth, total, timeStr, statusSuffix)
}

type barState struct {
	iteration int
	total     int
	startTime time.Time
	endTime   time.Time // zero if not done
	smoothed  float64   // EMA remaining-seconds; negative means not yet started
	errored   bool
	status    string
}

// MultiProgressBar renders N progress bars in-place (TTY) or one timestamped line per event (non-TTY).
type MultiProgressBar struct {
	n               int
	labels          []string
	tty             bool
	bars            []barState
	globalStart     time.Time
	overallSmoothed float64
	overallEnd      time.Time
	mu              sync.Mutex
	stop            chan struct{}
	done            chan struct{}
	closeOnce       sync.Once
}

// drawInitial is called from New before the render goroutine starts; safe without m.mu.
func (m *MultiProgressBar) drawInitial() {
	// Claim n+1 rows so scroll never happens mid-draw.
	fmt.Fprint(os.Stdout, strings.Repeat("\n", m.n+1))
	if m.n > 0 {
		fmt.Fprintf(os.Stdout, "\033[%dA", m.n)
	}
	for i := 0; i < m.n; i++ {
		line := formatBarLine(m.labels[i], 0, 0, 0, nil, false, false, "")
		fmt.Fprintf(os.Stdout, "\r%s\033[K\n", line)
	}
	line := formatBarLine("Total", 0, 0, 0, nil, false, false, "")
	fmt.Fprintf(os.Stdout, "\r%s\033[K", line)
	os.Stdout.Sync()
}

// redrawAll must be called with m.mu held.
func (m *MultiProgressBar) redrawAll() {
	if !m.tty {
		return
	}
	if m.n > 0 {
		fmt.Fprintf(os.Stdout, "\033[%dA", m.n)
	}
	now := time.Now()
	for i := 0; i < m.n; i++ {
		b := &m.bars[i]
		done := !b.endTime.IsZero()
		var elapsed time.Duration
		if done {
			elapsed = b.endTime.Sub(b.startTime)
		} else {
			elapsed = now.Sub(b.startTime)
		}
		var remaining *float64
		if b.total > 0 && !done && !b.errored {
			if b.iteration > 0 && b.total > b.iteration {
				raw := elapsed.Seconds() * float64(b.total-b.iteration) / float64(b.iteration)
				updateSmoothed(&b.smoothed, raw)
			}
			if b.smoothed >= 0 {
				v := b.smoothed
				remaining = &v
			}
		}
		line := formatBarLine(m.labels[i], b.iteration, b.total, elapsed, remaining, done, b.errored, b.status)
		fmt.Fprintf(os.Stdout, "\r%s\033[K\n", line)
	}

	// Total bar
	var overallIteration, overallTotal int
	for _, b := range m.bars {
		overallIteration += b.iteration
		overallTotal += b.total
	}
	overallDone := !m.overallEnd.IsZero()
	var overallElapsed time.Duration
	if overallDone {
		overallElapsed = m.overallEnd.Sub(m.globalStart)
	} else {
		overallElapsed = now.Sub(m.globalStart)
	}
	var overallRemaining *float64
	if overallTotal > 0 && !overallDone {
		if overallIteration > 0 && overallTotal > overallIteration {
			raw := overallElapsed.Seconds() * float64(overallTotal-overallIteration) / float64(overallIteration)
			updateSmoothed(&m.overallSmoothed, raw)
		}
		if m.overallSmoothed >= 0 {
			v := m.overallSmoothed
			overallRemaining = &v
		}
	}
	line := formatBarLine("Total", overallIteration, overallTotal, overallElapsed, overallRemaining, overallDone, false, "")
	fmt.Fprintf(os.Stdout, "\r%s\033[K", line)
	os.Stdout.Sync()
}

func (m *MultiProgressBar) run() {
	defer close(m.done)
	ticker := time.NewTicker(refreshInterval)
	defer ticker.Stop()
	for {
		select {
		case <-m.stop:
			// Final redraw owned by this goroutine to avoid a double-flush from Close.
			m.mu.Lock()
			m.redrawAll()
			m.mu.Unlock()
			return
		case <-ticker.C:
			m.mu.Lock()
			m.redrawAll()
			m.mu.Unlock()
		}
	}
}

// Updater returns an UpdateFunc for bar at index i.
func (m *MultiProgressBar) Updater(i int) UpdateFunc {
	return func(current, total int, status string) {
		m.mu.Lock()
		defer m.mu.Unlock()
		b := &m.bars[i]

		if !m.tty && status != "" && status != b.status {
			elapsed := time.Since(m.globalStart)
			fmt.Fprintf(os.Stdout, "[%s] %s: %s\n", fmtDuration(elapsed), m.labels[i], status)
			os.Stdout.Sync()
		}
		if b.total == 0 && total > 0 {
			b.startTime = time.Now()
			b.smoothed = -1
		}

		doneNow := current == total && total > 0 && b.endTime.IsZero()
		b.status = status
		b.iteration = current
		b.total = total

		if doneNow {
			b.endTime = time.Now()
			b.status = ""
			if !m.tty {
				elapsed := time.Since(m.globalStart)
				fmt.Fprintf(os.Stdout, "[%s] %s: done\n", fmtDuration(elapsed), m.labels[i])
				os.Stdout.Sync()
			}
			m.maybeMarkOverallDone()
		}
	}
}

// maybeMarkOverallDone sets m.overallEnd if every bar has terminated (done or errored).
// Caller must hold m.mu.
func (m *MultiProgressBar) maybeMarkOverallDone() {
	if !m.overallEnd.IsZero() {
		return
	}
	var latest time.Time
	for _, b := range m.bars {
		if b.endTime.IsZero() {
			return
		}
		if b.endTime.After(latest) {
			latest = b.endTime
		}
	}
	m.overallEnd = latest
}

// SetError marks bar i as errored and terminal so the overall Total bar can complete.
func (m *MultiProgressBar) SetError(i int) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.bars[i].errored = true
	if m.bars[i].endTime.IsZero() {
		m.bars[i].endTime = time.Now()
	}
	m.maybeMarkOverallDone()
	m.redrawAll()
}

// Close stops the refresh goroutine (which does the final redraw itself). Safe to call multiple times.
func (m *MultiProgressBar) Close() {
	m.closeOnce.Do(func() {
		close(m.stop)
		<-m.done
		if m.tty {
			fmt.Fprintln(os.Stdout)
			os.Stdout.Sync()
		}
	})
}

// New creates and starts a MultiProgressBar. Call Close when done.
func New(labels []string) *MultiProgressBar {
	n := len(labels)
	bars := make([]barState, n)
	now := time.Now()
	for i := range bars {
		bars[i] = barState{startTime: now, smoothed: -1}
	}
	mpb := &MultiProgressBar{
		n:               n,
		labels:          labels,
		tty:             isatty(),
		bars:            bars,
		globalStart:     now,
		overallSmoothed: -1,
		stop:            make(chan struct{}),
		done:            make(chan struct{}),
	}
	if mpb.tty {
		mpb.drawInitial()
	}
	go mpb.run()
	return mpb
}
