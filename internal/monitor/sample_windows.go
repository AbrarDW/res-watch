//go:build windows

package monitor

// Windows sampling reads every process's counters from ONE system snapshot per tick
// (NtQuerySystemInformation(SystemProcessInformation)). Asking for each process
// separately makes a tick O(n²): each per-process call scans the whole system
// (4-6 ms with ~400 processes, several seconds per tick).

import (
	"path/filepath"
	"strings"
	"syscall"
	"unsafe"

	"golang.org/x/sys/windows"
)

const pssSupported = false

func readPSS(int32) (int64, bool) { return 0, false }

const (
	systemProcessInformation   = 5
	statusInfoLengthMismatch   = 0xC0000004
	epochAsFiletime            = 116444736000000000 // 1970-01-01 in 100 ns ticks since 1601
	ticksPerSecond             = 10_000_000
	threadStateWaiting         = 5
	waitReasonSuspended        = 5
	processCommandLineInfo     = 60
	processBasicInformationCls = 0
)

var (
	ntdll                        = windows.NewLazySystemDLL("ntdll.dll")
	procNtQuerySystemInformation = ntdll.NewProc("NtQuerySystemInformation")
	procNtQueryInformationProc   = ntdll.NewProc("NtQueryInformationProcess")
	powrprof                     = windows.NewLazySystemDLL("powrprof.dll")
	procCallNtPowerInformation   = powrprof.NewProc("CallNtPowerInformation")
)

type unicodeString struct {
	Length        uint16
	MaximumLength uint16
	Buffer        *uint16
}

// systemProcessInfo is SYSTEM_PROCESS_INFORMATION (Go lays it out like the C struct).
type systemProcessInfo struct {
	NextEntryOffset              uint32
	NumberOfThreads              uint32
	WorkingSetPrivateSize        int64
	HardFaultCount               uint32
	NumberOfThreadsHighWatermark uint32
	CycleTime                    uint64
	CreateTime                   int64
	UserTime                     int64
	KernelTime                   int64
	ImageName                    unicodeString
	BasePriority                 int32
	UniqueProcessID              uintptr
	InheritedFromUniqueProcessID uintptr
	HandleCount                  uint32
	SessionID                    uint32
	UniqueProcessKey             uintptr
	PeakVirtualSize              uintptr
	VirtualSize                  uintptr
	PageFaultCount               uint32
	PeakWorkingSetSize           uintptr
	WorkingSetSize               uintptr
	QuotaPeakPagedPoolUsage      uintptr
	QuotaPagedPoolUsage          uintptr
	QuotaPeakNonPagedPoolUsage   uintptr
	QuotaNonPagedPoolUsage       uintptr
	PagefileUsage                uintptr
	PeakPagefileUsage            uintptr
	PrivatePageCount             uintptr
	ReadOperationCount           int64
	WriteOperationCount          int64
	OtherOperationCount          int64
	ReadTransferCount            int64
	WriteTransferCount           int64
	OtherTransferCount           int64
}

type systemThreadInfo struct {
	KernelTime      int64
	UserTime        int64
	CreateTime      int64
	WaitTime        uint32
	StartAddress    uintptr
	ClientID        [2]uintptr
	Priority        int32
	BasePriority    int32
	ContextSwitches uint32
	ThreadState     uint32
	WaitReason      uint32
}

// winProc is one process from the snapshot.
type winProc struct {
	pid, ppid int32
	name      string
	started   float64
	cpu       float64
	rss       int64
	read      int64
	write     int64
	threads   int
	suspended bool
}

// parseSnapshot walks a SystemProcessInformation buffer.
func parseSnapshot(buf []byte) []winProc {
	var out []winProc
	pSize, tSize := int(unsafe.Sizeof(systemProcessInfo{})), int(unsafe.Sizeof(systemThreadInfo{}))
	off := 0
	for off+pSize <= len(buf) {
		p := (*systemProcessInfo)(unsafe.Pointer(&buf[off]))
		n := int(p.NumberOfThreads)
		suspended := true
		for i := 0; i < n; i++ {
			t0 := off + pSize + i*tSize
			if t0+tSize > len(buf) {
				break
			}
			t := (*systemThreadInfo)(unsafe.Pointer(&buf[t0]))
			if t.ThreadState != threadStateWaiting || t.WaitReason != waitReasonSuspended {
				suspended = false
				break
			}
		}
		pid := int32(p.UniqueProcessID)
		name := ""
		if p.ImageName.Buffer != nil && p.ImageName.Length > 0 {
			name = windows.UTF16ToString(unsafe.Slice(p.ImageName.Buffer, p.ImageName.Length/2))
		} else if pid == 0 {
			name = "System Idle Process"
		}
		started := 0.0
		if p.CreateTime != 0 && pid != 0 && pid != 4 { // psutil reports 0.0 for the idle and System processes
			started = float64(p.CreateTime-epochAsFiletime) / ticksPerSecond
		}
		out = append(out, winProc{
			pid: pid, ppid: int32(p.InheritedFromUniqueProcessID), name: name, started: started,
			cpu: float64(p.UserTime+p.KernelTime) / ticksPerSecond, rss: int64(p.WorkingSetSize),
			read: p.ReadTransferCount, write: p.WriteTransferCount, threads: n, suspended: suspended,
		})
		if p.NextEntryOffset == 0 {
			break
		}
		off += int(p.NextEntryOffset)
	}
	return out
}

type windowsSampler struct{ buf []byte }

type sampler interface{ sample(c *Collector) []raw }

func newSampler() sampler { return &windowsSampler{buf: make([]byte, 1<<20)} }

// snapshot returns every process, or nil if the call failed.
func (s *windowsSampler) snapshot() []winProc {
	for i := 0; i < 5; i++ {
		var needed uint32
		r, _, _ := procNtQuerySystemInformation.Call(systemProcessInformation, uintptr(unsafe.Pointer(&s.buf[0])),
			uintptr(len(s.buf)), uintptr(unsafe.Pointer(&needed)))
		if uint32(r) == statusInfoLengthMismatch {
			size := int(needed)
			if size < len(s.buf) {
				size = len(s.buf)
			}
			s.buf = make([]byte, size*3/2) // processes can appear between calls: leave headroom
			continue
		}
		if r != 0 {
			return nil
		}
		return parseSnapshot(s.buf)
	}
	return nil
}

func (s *windowsSampler) sample(c *Collector) []raw {
	snap := s.snapshot()
	out := make([]raw, 0, len(snap))
	for _, w := range snap {
		w := w
		st := c.staticFor(w.pid, w.started, func() *staticInfo { return readStaticWindows(w.pid, w.name) })
		status := "running"
		if w.suspended {
			status = "stopped"
		}
		cpu, rss, threads := w.cpu, w.rss, w.threads
		out = append(out, raw{pid: w.pid, ppid: w.ppid, started: w.started, static: st, status: &status,
			threads: &threads, cpu: &cpu, rss: &rss, io: &[2]int64{w.read, w.write}, denied: st.denied})
	}
	return out
}

func openLimited(pid int32) (windows.Handle, error) {
	return windows.OpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION, false, uint32(pid))
}

func processExe(pid int32) (string, bool) {
	if pid == 0 || pid == 4 {
		return "", false
	}
	h, err := openLimited(pid)
	if err != nil {
		return "", false
	}
	defer windows.CloseHandle(h)
	buf := make([]uint16, windows.MAX_LONG_PATH)
	n := uint32(len(buf))
	if err := windows.QueryFullProcessImageName(h, 0, &buf[0], &n); err != nil {
		return "", false
	}
	return windows.UTF16ToString(buf[:n]), true
}

func processUser(pid int32) *string {
	if pid == 0 || pid == 4 {
		u := `NT AUTHORITY\SYSTEM`
		return &u
	}
	h, err := openLimited(pid)
	if err != nil {
		return nil
	}
	defer windows.CloseHandle(h)
	var tok windows.Token
	if err := windows.OpenProcessToken(h, windows.TOKEN_QUERY, &tok); err != nil {
		return nil
	}
	defer tok.Close()
	tu, err := tok.GetTokenUser()
	if err != nil {
		return nil
	}
	account, domain, _, err := tu.User.Sid.LookupAccount("")
	if err != nil {
		return nil
	}
	u := domain + `\` + account
	return &u
}

func processCmdline(pid int32) ([]string, bool) {
	if pid == 0 || pid == 4 {
		return []string{}, true
	}
	h, err := openLimited(pid)
	if err != nil {
		return nil, false
	}
	defer windows.CloseHandle(h)
	buf := make([]byte, 4096)
	for i := 0; i < 4; i++ {
		var ret uint32
		r, _, _ := procNtQueryInformationProc.Call(uintptr(h), processCommandLineInfo, uintptr(unsafe.Pointer(&buf[0])),
			uintptr(len(buf)), uintptr(unsafe.Pointer(&ret)))
		if uint32(r) == statusInfoLengthMismatch || uint32(r) == 0x80000005 || uint32(r) == 0xC0000023 {
			if int(ret) <= len(buf) {
				ret = uint32(len(buf) * 2)
			}
			buf = make([]byte, ret)
			continue
		}
		if r != 0 {
			return nil, false
		}
		us := (*unicodeString)(unsafe.Pointer(&buf[0]))
		if us.Buffer == nil || us.Length == 0 {
			return []string{}, true
		}
		line := windows.UTF16ToString(unsafe.Slice(us.Buffer, us.Length/2))
		return splitCommandLine(line), true
	}
	return nil, false
}

// splitCommandLine splits like CommandLineToArgvW, which psutil uses.
func splitCommandLine(line string) []string {
	if strings.TrimSpace(line) == "" {
		return []string{}
	}
	args, err := windows.DecomposeCommandLine(strings.ReplaceAll(line, "\x00", " "))
	if err != nil {
		return []string{line}
	}
	return args
}

// readStaticWindows mirrors psutil: name is the exe's base name (snapshot name when the exe is unreadable).
func readStaticWindows(pid int32, snapName string) *staticInfo {
	info := &staticInfo{}
	exe, ok := processExe(pid)
	switch {
	case pid == 0:
		info.name = "System Idle Process"
	case pid == 4:
		info.name = "System"
	case ok:
		info.name = filepath.Base(exe)
		if exe == "" {
			info.name = ""
		}
	default:
		info.name = snapName
	}
	if ok && exe != "" {
		info.exe = &exe
	}
	info.user = processUser(pid)
	if cmd, ok := processCmdline(pid); ok {
		info.cmd = truncRunes(strings.Join(cmd, " "), 400)
	}
	return info
}

// processCwd reads the current directory from the process environment block.
func processCwd(pid int32) *string {
	h, err := windows.OpenProcess(windows.PROCESS_QUERY_INFORMATION|windows.PROCESS_VM_READ, false, uint32(pid))
	if err != nil {
		return nil
	}
	defer windows.CloseHandle(h)
	var pbi windows.PROCESS_BASIC_INFORMATION
	var ret uint32
	if err := windows.NtQueryInformationProcess(h, windows.ProcessBasicInformation, unsafe.Pointer(&pbi),
		uint32(unsafe.Sizeof(pbi)), &ret); err != nil || pbi.PebBaseAddress == nil {
		return nil
	}
	var peb windows.PEB
	if err := windows.ReadProcessMemory(h, uintptr(unsafe.Pointer(pbi.PebBaseAddress)), (*byte)(unsafe.Pointer(&peb)),
		unsafe.Sizeof(peb), nil); err != nil || peb.ProcessParameters == nil {
		return nil
	}
	var params windows.RTL_USER_PROCESS_PARAMETERS
	if err := windows.ReadProcessMemory(h, uintptr(unsafe.Pointer(peb.ProcessParameters)), (*byte)(unsafe.Pointer(&params)),
		unsafe.Sizeof(params), nil); err != nil {
		return nil
	}
	n := params.CurrentDirectory.DosPath.Length / 2
	if n == 0 || params.CurrentDirectory.DosPath.Buffer == nil {
		return nil
	}
	buf := make([]uint16, n)
	if err := windows.ReadProcessMemory(h, uintptr(unsafe.Pointer(params.CurrentDirectory.DosPath.Buffer)),
		(*byte)(unsafe.Pointer(&buf[0])), uintptr(n)*2, nil); err != nil {
		return nil
	}
	s := windows.UTF16ToString(buf)
	if len(s) > 3 { // psutil strips the trailing backslash except for a drive root
		s = strings.TrimRight(s, `\`)
	}
	return &s
}

func priorityClass(pid int32) any {
	h, err := openLimited(pid)
	if err != nil {
		return nil
	}
	defer windows.CloseHandle(h)
	r, _, _ := syscall.SyscallN(procGetPriorityClass.Addr(), uintptr(h))
	if r == 0 {
		return nil
	}
	return int(r)
}

var procGetPriorityClass = windows.NewLazySystemDLL("kernel32.dll").NewProc("GetPriorityClass")

func processDetail(pid int32) map[string]any {
	var w *winProc
	for _, p := range (&windowsSampler{buf: make([]byte, 1<<20)}).snapshot() {
		if p.pid == pid {
			p := p
			w = &p
			break
		}
	}
	if w == nil {
		return nil
	}
	st := readStaticWindows(pid, w.name)
	status := "running"
	if w.suspended {
		status = "stopped"
	}
	d := map[string]any{"pid": pid, "name": st.name, "ppid": w.ppid, "started": w.started, "status": status,
		"exe": st.exe, "cwd": nil, "username": st.user, "nice": priorityClass(pid), "num_threads": w.threads}
	if cwd := processCwd(pid); cwd != nil {
		d["cwd"] = *cwd
	}
	if cmd, ok := processCmdline(pid); ok {
		d["cmdline"] = cmd
	} else {
		d["cmdline"] = nil
	}
	return d
}

func platformName() string {
	v := windows.RtlGetVersion()
	rel := "10"
	if v.MajorVersion == 10 && v.BuildNumber >= 22000 {
		rel = "11"
	} else if v.MajorVersion != 10 {
		rel = itoa(int(v.MajorVersion)) + "." + itoa(int(v.MinorVersion))
	}
	return "Windows " + rel
}

// cpuFreq is the current MHz of the first processor, as psutil.cpu_freq() reports it on Windows.
func cpuFreq() any {
	type ppi struct{ Number, MaxMhz, CurrentMhz, MhzLimit, MaxIdleState, CurrentIdleState uint32 }
	n := int(windows.GetActiveProcessorCount(windows.ALL_PROCESSOR_GROUPS))
	if n <= 0 {
		n = 1
	}
	buf := make([]ppi, n)
	r, _, _ := procCallNtPowerInformation.Call(11, 0, 0, uintptr(unsafe.Pointer(&buf[0])), uintptr(n)*unsafe.Sizeof(ppi{}))
	if r != 0 || buf[0].CurrentMhz == 0 {
		return nil
	}
	return int(buf[0].CurrentMhz)
}

// windowsProductName reads FileDescription from an executable's version info ("Microsoft Edge" for msedge.exe).
func windowsProductName(exe string) string {
	var zero windows.Handle
	size, err := windows.GetFileVersionInfoSize(exe, &zero)
	if err != nil || size == 0 {
		return ""
	}
	data := make([]byte, size)
	if err := windows.GetFileVersionInfo(exe, 0, size, unsafe.Pointer(&data[0])); err != nil {
		return ""
	}
	var langs [][2]uint16
	var p unsafe.Pointer
	var l uint32
	if windows.VerQueryValue(unsafe.Pointer(&data[0]), `\VarFileInfo\Translation`, unsafe.Pointer(&p), &l) == nil && l >= 4 {
		words := unsafe.Slice((*uint16)(p), l/2)
		for i := 0; i+1 < len(words); i += 2 {
			langs = append(langs, [2]uint16{words[i], words[i+1]})
		}
	}
	langs = append(langs, [2]uint16{0x0409, 0x04B0}, [2]uint16{0x0409, 0x04E4})
	for _, lc := range langs {
		key := `\StringFileInfo\` + hex4(lc[0]) + hex4(lc[1]) + `\FileDescription`
		if windows.VerQueryValue(unsafe.Pointer(&data[0]), key, unsafe.Pointer(&p), &l) == nil && l > 1 {
			text := strings.TrimSpace(strings.TrimRight(windows.UTF16ToString(unsafe.Slice((*uint16)(p), l)), "\x00"))
			if text != "" {
				return text
			}
		}
	}
	return ""
}

func hex4(v uint16) string {
	const digits = "0123456789abcdef"
	return string([]byte{digits[v>>12&0xf], digits[v>>8&0xf], digits[v>>4&0xf], digits[v&0xf]})
}
