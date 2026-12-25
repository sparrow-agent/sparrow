package main

import (
	"fmt"
	"os"
	"os/exec"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"github.com/sparrow-agent/sparrow/app/theme"
)

const frameRingCap = 600

// metricsCollector samples RSS, Go HeapAlloc, Goroutines, and frame-time
// percentiles from ui.AfterFrame. Note: ui.AfterFrame fires only when the
// window presents a frame; cross-check GPU presentation times with
// MTL_HUD_ENABLED=1 when validating P1 on Apple Silicon.
type metricsCollector struct {
	rssMB      *ui.Signal[float64]
	heapMB     *ui.Signal[float64]
	goroutines *ui.Signal[int]
	p50MS      *ui.Signal[float64]
	p95MS      *ui.Signal[float64]
	p99MS      *ui.Signal[float64]
	frames     *ui.Signal[int]

	mu       sync.Mutex
	samples  []float64
	idx      int
	full     bool
	lastAt   time.Time
	peakRSS  float64
	frameCnt int
}

func newMetricsCollector(c *ui.Context) *metricsCollector {
	m := &metricsCollector{
		rssMB:      ui.NewSignal(0.0),
		heapMB:     ui.NewSignal(0.0),
		goroutines: ui.NewSignal(runtime.NumGoroutine()),
		p50MS:      ui.NewSignal(0.0),
		p95MS:      ui.NewSignal(0.0),
		p99MS:      ui.NewSignal(0.0),
		frames:     ui.NewSignal(0),
		samples:    make([]float64, frameRingCap),
	}

	ui.AfterFrame(func() {
		now := time.Now()
		m.mu.Lock()
		if !m.lastAt.IsZero() {
			dt := float64(now.Sub(m.lastAt).Microseconds()) / 1000.0
			// Ignore idle gaps longer than 250ms so resting periods don't skew p95.
			if dt > 0 && dt < 250 {
				m.samples[m.idx] = dt
				m.idx = (m.idx + 1) % frameRingCap
				if m.idx == 0 {
					m.full = true
				}
				m.frameCnt++
			}
		}
		m.lastAt = now
		m.mu.Unlock()
	})

	done := make(chan struct{})
	ui.OnCleanup(func() { close(done) })

	pid := os.Getpid()
	go func() {
		ticker := time.NewTicker(time.Second)
		defer ticker.Stop()
		for {
			rss := readRSSMB(pid)
			var ms runtime.MemStats
			runtime.ReadMemStats(&ms)
			heap := float64(ms.HeapAlloc) / (1024 * 1024)
			gor := runtime.NumGoroutine()
			p50, p95, p99, fc := m.percentiles()

			m.mu.Lock()
			if rss > m.peakRSS {
				m.peakRSS = rss
			}
			m.mu.Unlock()

			c.Post(func() {
				m.rssMB.Set(rss)
				m.heapMB.Set(heap)
				m.goroutines.Set(gor)
				m.p50MS.Set(p50)
				m.p95MS.Set(p95)
				m.p99MS.Set(p99)
				m.frames.Set(fc)
			})

			select {
			case <-done:
				return
			case <-ticker.C:
			}
		}
	}()

	return m
}

func (m *metricsCollector) resetFrames() {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.idx = 0
	m.full = false
	m.lastAt = time.Time{}
	m.frameCnt = 0
	m.peakRSS = readRSSMB(os.Getpid())
}

func (m *metricsCollector) currentRSSAndPeak() (float64, float64) {
	rss := readRSSMB(os.Getpid())
	m.mu.Lock()
	defer m.mu.Unlock()
	if rss > m.peakRSS {
		m.peakRSS = rss
	}
	return rss, m.peakRSS
}

func (m *metricsCollector) percentiles() (p50, p95, p99 float64, count int) {
	m.mu.Lock()
	defer m.mu.Unlock()
	count = m.frameCnt
	n := m.idx
	if m.full {
		n = frameRingCap
	}
	if n == 0 {
		return 0, 0, 0, count
	}
	buf := make([]float64, n)
	copy(buf, m.samples[:n])
	slices.Sort(buf)
	pick := func(p float64) float64 {
		pos := int(float64(len(buf)-1) * p)
		return buf[pos]
	}
	return pick(0.50), pick(0.95), pick(0.99), count
}

func readRSSMB(pid int) float64 {
	out, err := exec.Command("ps", "-o", "rss=", "-p", strconv.Itoa(pid)).Output()
	if err != nil {
		return 0
	}
	kb, err := strconv.ParseFloat(strings.TrimSpace(string(out)), 64)
	if err != nil {
		return 0
	}
	return kb / 1024.0
}

func metricsBar(m *metricsCollector) {
	ui.Row().Style(
		s.Width(s.Fill),
		s.Padding(6, 16),
		s.Gap(18),
		s.Align(s.Center),
		s.Background(s.Palette.Surface),
	).Children(func() {
		ui.Text(func() string {
			return fmt.Sprintf("PID %d  |  RSS %.1f MB  |  Heap %.1f MB  |  Goroutines %d  |  Frame p50/p95/p99: %.1f / %.1f / %.1f ms (n=%d)",
				os.Getpid(),
				m.rssMB.Get(),
				m.heapMB.Get(),
				m.goroutines.Get(),
				m.p50MS.Get(),
				m.p95MS.Get(),
				m.p99MS.Get(),
				m.frames.Get(),
			)
		}).Style(theme.Mono)
		ui.Box().Style(s.Grow(1))
		ui.Text("Tip: set MTL_HUD_ENABLED=1 to cross-check GPU frames").Style(theme.Muted)
	})
}
