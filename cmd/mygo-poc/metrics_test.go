package main

import (
	"sync"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"
)

func newTestMetricsCollector() *metricsCollector {
	return &metricsCollector{
		samples: make([]float64, frameRingCap),
	}
}

func TestMetricsActiveWindowRetainsStallFrames(t *testing.T) {
	m := newTestMetricsCollector()
	m.beginMeasurement()

	for range 19 {
		m.recordFrameDelta(8.0)
	}
	// A 300ms stall during an active measurement window MUST be recorded.
	m.recordFrameDelta(300.0)

	st := m.stats()
	if st.frames != 20 {
		t.Fatalf("frames = %d, want 20", st.frames)
	}
	if st.droppedIdle != 0 {
		t.Fatalf("droppedIdle = %d, want 0", st.droppedIdle)
	}
	if st.maxMS != 300.0 {
		t.Fatalf("maxMS = %v, want 300", st.maxMS)
	}
	if st.longFrames != 1 {
		t.Fatalf("longFrames = %d, want 1", st.longFrames)
	}
	if st.jankFrames != 1 {
		t.Fatalf("jankFrames = %d, want 1", st.jankFrames)
	}
	if st.p99MS != 300.0 {
		t.Fatalf("p99MS = %v, want 300", st.p99MS)
	}
}

func TestMetricsIdleWindowDropsIdleGapAndTracksCount(t *testing.T) {
	m := newTestMetricsCollector()
	m.recordFrameDelta(8.0)
	m.recordFrameDelta(300.0)

	st := m.stats()
	if st.frames != 1 {
		t.Fatalf("frames = %d, want 1", st.frames)
	}
	if st.droppedIdle != 1 {
		t.Fatalf("droppedIdle = %d, want 1", st.droppedIdle)
	}
	if st.maxMS != 8.0 {
		t.Fatalf("maxMS = %v, want 8", st.maxMS)
	}
	if st.jankFrames != 0 {
		t.Fatalf("jankFrames = %d, want 0", st.jankFrames)
	}
}

func TestMetricsSnapshotMethodsAreConcurrentSafe(t *testing.T) {
	m := newTestMetricsCollector()
	m.curRSS = 42.5
	m.peakRSS = 42.5

	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		for range 200 {
			m.beginMeasurement()
			m.recordFrameDelta(10.0)
			m.endMeasurement()
		}
	}()
	go func() {
		defer wg.Done()
		for range 200 {
			cur, peak := m.currentRSSAndPeak()
			if cur != 42.5 || peak != 42.5 {
				t.Errorf("unexpected RSS snapshot: cur=%v peak=%v", cur, peak)
			}
			_ = m.stats()
		}
	}()
	wg.Wait()
}

func TestP1MeasurementEndsOnStopAndUnmount(t *testing.T) {
	m := newTestMetricsCollector()
	tab := ui.NewSignal(0)
	tt := ui.NewTester(func() {
		ui.TabPanels(tab, func() { p1StreamView(ui.Current(), m) }, func() { ui.Text("Other tab") })
	}, 1120, 780)
	defer tt.Close()
	click := func(label string) {
		t.Helper()
		if err := tt.Click(label); err != nil {
			t.Fatal(err)
		}
	}
	click("Start 50 tok/s")
	if !m.active {
		t.Fatal("P1 did not start a measurement")
	}
	m.recordFrameDelta(300)
	click("Stop")
	for deadline := time.Now().Add(3 * time.Second); m.active && time.Now().Before(deadline); {
		time.Sleep(5 * time.Millisecond)
		tt.Frame()
	}
	if m.active || m.stats().maxMS < 300 {
		t.Fatalf("stop lost the measurement: active=%v, stats=%+v", m.active, m.stats())
	}
	click("Start 50 tok/s")
	if !m.active || m.stats().frames != 0 {
		t.Fatal("restart did not reset the measurement")
	}
	tab.Set(1)
	tt.Frame()
	if m.active {
		t.Fatal("measurement still active after switching away from P1")
	}
}
