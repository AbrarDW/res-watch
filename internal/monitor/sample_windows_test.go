//go:build windows

package monitor

import (
	"os"
	"testing"
	"unsafe"
)

const (
	running, waiting, suspendedReason, executive = 2, 5, 5, 0
)

// build makes a SystemProcessInformation buffer: [(pid, [(state, wait reason)])].
func build(procs []struct {
	pid     int
	threads [][2]uint32
}) []byte {
	pSize, tSize := int(unsafe.Sizeof(systemProcessInfo{})), int(unsafe.Sizeof(systemThreadInfo{}))
	size := 64
	for _, p := range procs {
		size += pSize + tSize*len(p.threads)
	}
	buf := make([]byte, size)
	off := 0
	for i, p := range procs {
		entry := pSize + tSize*len(p.threads)
		sp := (*systemProcessInfo)(unsafe.Pointer(&buf[off]))
		sp.UniqueProcessID = uintptr(p.pid)
		sp.NumberOfThreads = uint32(len(p.threads))
		if i < len(procs)-1 {
			sp.NextEntryOffset = uint32(entry)
		}
		for j, th := range p.threads {
			st := (*systemThreadInfo)(unsafe.Pointer(&buf[off+pSize+j*tSize]))
			st.ThreadState, st.WaitReason = th[0], th[1]
		}
		off += entry
	}
	return buf
}

type tp = struct {
	pid     int
	threads [][2]uint32
}

func TestStructSizesMatchX64Layout(t *testing.T) {
	if unsafe.Sizeof(uintptr(0)) == 8 {
		if unsafe.Sizeof(systemProcessInfo{}) != 256 || unsafe.Sizeof(systemThreadInfo{}) != 80 {
			t.Fatal(unsafe.Sizeof(systemProcessInfo{}), unsafe.Sizeof(systemThreadInfo{}))
		}
	}
}

func TestParseCountsThreadsAndSuspended(t *testing.T) {
	buf := build([]tp{
		{0, [][2]uint32{{running, 0}}},
		{100, [][2]uint32{{waiting, suspendedReason}, {waiting, suspendedReason}}}, // fully suspended
		{200, [][2]uint32{{waiting, suspendedReason}, {running, 0}}},               // one thread still runs
		{300, [][2]uint32{{waiting, executive}, {waiting, executive}, {waiting, executive}}},
	})
	got := map[int32][2]any{}
	for _, p := range parseSnapshot(buf) {
		got[p.pid] = [2]any{p.threads, p.suspended}
	}
	want := map[int32][2]any{0: {1, false}, 100: {2, true}, 200: {2, false}, 300: {3, false}}
	for k, v := range want {
		if got[k] != v {
			t.Fatalf("pid %d: %v, want %v", k, got[k], v)
		}
	}
}

func TestParseConvertsUnits(t *testing.T) {
	buf := build([]tp{{100, [][2]uint32{{running, 0}}}})
	p := (*systemProcessInfo)(unsafe.Pointer(&buf[0]))
	p.CreateTime = epochAsFiletime + 1_700_000_000*ticksPerSecond
	p.UserTime, p.KernelTime = 15_000_000, 5_000_000 // 1.5 s + 0.5 s
	p.WorkingSetSize, p.ReadTransferCount, p.WriteTransferCount = 4096, 10, 20
	p.InheritedFromUniqueProcessID = 4
	r := parseSnapshot(buf)[0]
	if r.started != 1_700_000_000 || r.cpu != 2 || r.rss != 4096 || r.read != 10 || r.write != 20 || r.ppid != 4 {
		t.Fatalf("%+v", r)
	}
}

func TestSnapshotMatchesOwnProcess(t *testing.T) {
	s := &windowsSampler{buf: make([]byte, 4096)} // also exercises growing the buffer
	snap := s.snapshot()
	if len(snap) < 10 {
		t.Fatal(len(snap))
	}
	for _, p := range snap {
		if p.pid == int32(os.Getpid()) {
			if p.threads < 1 || p.suspended || p.cpu <= 0 || p.rss <= 0 || p.ppid != int32(os.Getppid()) {
				t.Fatalf("%+v", p)
			}
			return
		}
	}
	t.Fatal("own process missing")
}
