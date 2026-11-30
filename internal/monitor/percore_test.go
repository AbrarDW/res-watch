package monitor

import (
	"strconv"
	"testing"
	"time"
)

const statLine = "1234 (my (weird) proc) R 1 1234 1234 0 -1 4194304 100 0 0 0 250 50 0 0 20 0 3 0 100 " +
	"1000000 200 18446744073709551615 1 1 0 0 0 0 0 0 0 0 0 0 17 5 0 0 0 0 0"

func TestParseStatHandlesParensInName(t *testing.T) {
	ticks, cpu, err := ParseStat(statLine)
	if err != nil || ticks != 300 || cpu != 5 {
		t.Fatal(ticks, cpu, err)
	}
	if _, _, err := ParseStat("garbage"); err == nil {
		t.Fatal("garbage must fail")
	}
}

func TestBurnLoopLandsOnOneCoreAndSumsToTotal(t *testing.T) {
	if !PerCoreSupported {
		t.Skip("Linux only")
	}
	b := child(t, "burn")
	pid := int32(b.Process.Pid)
	tr := NewPerCoreTracker(0)
	time.Sleep(200 * time.Millisecond)
	tr.Sample([]int32{pid}, mono())
	time.Sleep(time.Second)
	cores := tr.Sample([]int32{pid}, mono())[pid]
	total, max := 0.0, 0.0
	for _, c := range cores {
		total += c
		if c > max {
			max = c
		}
	}
	if total <= 50 || total > 105 {
		t.Fatalf("total %v: %v", total, cores)
	}
	if max <= 0.5*total { // mostly on one core (it may migrate once)
		t.Fatalf("spread: %v", cores)
	}
}

func TestPinnedProcessIsAttributedToItsCore(t *testing.T) {
	core, ok := lastAllowedCore()
	if !PerCoreSupported || !ok {
		t.Skip("needs Linux affinity")
	}
	b := child(t, "burn", "RESWATCH_TEST_CORE="+strconv.Itoa(core))
	pid := int32(b.Process.Pid)
	time.Sleep(300 * time.Millisecond)
	tr := NewPerCoreTracker(0)
	tr.Sample([]int32{pid}, mono())
	time.Sleep(time.Second)
	cores := tr.Sample([]int32{pid}, mono())[pid]
	rest := 0.0
	for i, c := range cores {
		if i != core {
			rest += c
		}
	}
	if cores[core] <= 60 || rest >= 5 {
		t.Fatalf("core %d: %v", core, cores)
	}
}

var monoStart = time.Now()

func mono() float64 { return time.Since(monoStart).Seconds() }
