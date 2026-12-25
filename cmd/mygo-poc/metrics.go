package main

import (
	"context"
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

const (
	frameRingCap = 600
	longFrameMS  = 16.67
	idleCutoffMS = 250.0
	psTimeout    = 500 * time.Millisecond
)

type frameStats struct {
	p50MS       float64
	p95MS       float64
	p99MS       float64
	maxMS       float64
	frames      int
	longFrames  int
	jankFrames  int
	droppedIdle int
}

// metricsCollector samples RSS on a background goroutine (never spawning `ps`
// on the UI thread) and tracks frame-time percentiles from ui.AfterFrame.
// During an active measurement window (beginMeasurement..endMeasurement), long
// frames >= 250ms are retained so stalls cannot be masked. Cross-check GPU
// presentation times with MTL_HUD_ENABLED=1 when validating P1 on Apple Silicon.
type metricsCollector struct {
	rssMB       *ui.Signal[float64]
	heapMB      *ui.Signal[float64]
	goroutines  *ui.Signal[int]
	p50MS       *ui.Signal[float64]
	p95MS       *ui.Signal[float64]
	p99MS       *ui.Signal[float64]
	maxMS       *ui.Signal[float64]
	frames      *ui.Signal[int]
	longFrames  *ui.Signal[int]
	droppedIdle *ui.Signal[int]

	mu         sync.Mutex
	samples    []float64
	idx        int
	full       bool
	lastAt     time.Time
	active     bool
	maxDeltaMS float64
	frameCnt   int
	longCnt    int
	jankCnt    int
	droppedCnt int
	curRSS     float64
	peakRSS    float64
}

func newMetricsCollector(c *ui.Context) *metricsCollector {
	m := &metricsCollector{
		rssMB:       ui.NewSignal(0.0),
		heapMB:      ui.NewSignal(0.0),
		goroutines:  ui.NewSignal(runtime.NumGoroutine()),
		p50MS:       ui.NewSignal(0.0),
		p95MS:       ui.NewSignal(0.0),
		p99MS:       ui.NewSignal(0.0),
		maxMS:       ui.NewSignal(0.0),
		frames:      ui.NewSignal(0),
		longFrames:  ui.NewSignal(0),
		droppedIdle: ui.NewSignal(0),
		samples:     make([]float64, frameRingCap),
	}

	ui.AfterFrame(func() {
		now := time.Now()
		m.mu.Lock()
		if !m.lastAt.IsZero() {
			dt := float64(now.Sub(m.lastAt).Microseconds()) / 1000.0
			m.recordFrameDeltaLocked(dt)
		}
		m.lastAt = now
		m.mu.Unlock()
	})

	ctx, cancel := context.WithCancel(context.Background())
	ui.OnCleanup(cancel)

	pid := os.Getpid()
	go func() {
		sampleOnce := func() {
			rss := readRSSMB(ctx, pid)
			var ms runtime.MemStats
			runtime.ReadMemStats(&ms)
			heap := float64(ms.HeapAlloc) / (1024 * 1024)
			gor := runtime.NumGoroutine()

			m.mu.Lock()
			if rss > 0 {
				m.curRSS = rss
				if rss > m.peakRSS {
					m.peakRSS = rss
				}
			}
			curRSS := m.curRSS
			st := m.statsLocked()
			m.mu.Unlock()

			if ctx.Err() != nil {
				return
			}
			c.Post(func() {
				if ctx.Err() != nil {
					return
				}
				m.rssMB.Set(curRSS)
				m.heapMB.Set(heap)
				m.goroutines.Set(gor)
				m.p50MS.Set(st.p50MS)
				m.p95MS.Set(st.p95MS)
				m.p99MS.Set(st.p99MS)
				m.maxMS.Set(st.maxMS)
				m.frames.Set(st.frames)
				m.longFrames.Set(st.longFrames)
				m.droppedIdle.Set(st.droppedIdle)
			})
		}

		sampleOnce()
		ticker := time.NewTicker(time.Second)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				sampleOnce()
			}
		}
	}()

	return m
}

func (m *metricsCollector) beginMeasurement() {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.idx = 0
	m.full = false
	m.lastAt = time.Now()
	m.active = true
	m.maxDeltaMS = 0
	m.frameCnt = 0
	m.longCnt = 0
	m.jankCnt = 0
	m.droppedCnt = 0
	m.peakRSS = m.curRSS
}

func (m *metricsCollector) endMeasurement() {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.active = false
	m.lastAt = time.Time{}
}

func (m *metricsCollector) recordFrameDelta(dtMS float64) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.recordFrameDeltaLocked(dtMS)
}

func (m *metricsCollector) recordFrameDeltaLocked(dtMS float64) {
	if dtMS <= 0 {
		return
	}
	if !m.active && dtMS >= idleCutoffMS {
		m.droppedCnt++
		return
	}
	m.samples[m.idx] = dtMS
	m.idx = (m.idx + 1) % frameRingCap
	if m.idx == 0 {
		m.full = true
	}
	m.frameCnt++
	if dtMS > m.maxDeltaMS {
		m.maxDeltaMS = dtMS
	}
	if dtMS >= longFrameMS {
		m.longCnt++
	}
	if dtMS >= idleCutoffMS {
		m.jankCnt++
	}
}

// currentRSSAndPeak returns the latest RSS snapshot sampled by the background
// goroutine without spawning any subprocess on the UI thread.
func (m *metricsCollector) currentRSSAndPeak() (float64, float64) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.curRSS, m.peakRSS
}

func (m *metricsCollector) stats() frameStats {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.statsLocked()
}

func (m *metricsCollector) statsLocked() frameStats {
	st := frameStats{
		maxMS:       m.maxDeltaMS,
		frames:      m.frameCnt,
		longFrames:  m.longCnt,
		jankFrames:  m.jankCnt,
		droppedIdle: m.droppedCnt,
	}
	n := m.idx
	if m.full {
		n = frameRingCap
	}
	if n == 0 {
		return st
	}
	buf := make([]float64, n)
	copy(buf, m.samples[:n])
	slices.Sort(buf)
	// Nearest rank, ceil(n*p/100). A single stall in 20 frames is the p99.
	pick := func(p int) float64 { return buf[(n*p-1)/100] }
	st.p50MS = pick(50)
	st.p95MS = pick(95)
	st.p99MS = pick(99)
	return st
}

func readRSSMB(parent context.Context, pid int) float64 {
	ctx, cancel := context.WithTimeout(parent, psTimeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, "ps", "-o", "rss=", "-p", strconv.Itoa(pid))
	cmd.WaitDelay = 100 * time.Millisecond
	out, err := cmd.Output()
	if err != nil {
		return 0
	}
	kb, err := strconv.ParseFloat(strings.TrimSpace(string(out)), 64)
	if err != nil {
		return 0
	}
	return kb / 1024.0
}

func formatRSS(mb float64) string {
	if mb <= 0 {
		return "unavailable"
	}
	return fmt.Sprintf("%.1f MB", mb)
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
			return fmt.Sprintf("PID %d | RSS %s | Heap %.1f MB | Gor %d | Frame p50/p95/p99/max: %.1f/%.1f/%.1f/%.1f ms (n=%d, long=%d, idle-drop=%d)",
				os.Getpid(),
				formatRSS(m.rssMB.Get()),
				m.heapMB.Get(),
				m.goroutines.Get(),
				m.p50MS.Get(),
				m.p95MS.Get(),
				m.p99MS.Get(),
				m.maxMS.Get(),
				m.frames.Get(),
				m.longFrames.Get(),
				m.droppedIdle.Get(),
			)
		}).Style(theme.Mono)
		ui.Box().Style(s.Grow(1))
		ui.Text("MTL_HUD_ENABLED=1 for GPU").Style(theme.Muted)
	})
}
