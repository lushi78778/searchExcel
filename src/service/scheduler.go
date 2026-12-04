package service

import (
	"context"
	"log"
	"os"
	"runtime"
	"runtime/debug"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/shirou/gopsutil/v4/cpu"
	"github.com/shirou/gopsutil/v4/mem"
)

// Logical processors are execution slots, not physical cores. Respect affinity,
// container quotas and an explicitly configured GOMAXPROCS in the parent.
func workerCount(env string, maximum int) int {
	if n, err := strconv.Atoi(os.Getenv(env)); err == nil && n > 0 {
		return min(n, maximum)
	}
	n := min(runtime.NumCPU(), runtime.GOMAXPROCS(0))
	if n > 2 {
		n-- // leave an execution slot for the UI, writer and other applications
	}
	return max(1, min(n, maximum))
}

type resourceSample struct {
	total, available uint64
	busy             float64 // -1 when no valid CPU interval is available
}

type resourceScheduler struct {
	mu                     sync.Mutex
	name                   string
	limit, ceiling, active int
	peak                   int
	cost                   uint64
	manual                 bool
	last                   time.Time
	previous               *cpu.TimesStat
	probe                  func() resourceSample
	changed                chan struct{}
}

func newResourceScheduler(env string, baseline, maximum int) *resourceScheduler {
	s := &resourceScheduler{name: env, ceiling: workerCount(env, maximum), changed: make(chan struct{})}
	s.limit = min(baseline, s.ceiling)
	n, err := strconv.Atoi(os.Getenv(env))
	s.manual = err == nil && n > 0
	if s.manual {
		s.limit = s.ceiling
	}
	s.cost = map[string]uint64{"EXTRACT_WORKERS": 64 << 20, "CONVERT_WORKERS": 384 << 20, "INDEX_WORKERS": 256 << 20}[env]
	s.probe = s.sample
	s.refresh(time.Now())
	return s
}

func (s *resourceScheduler) sample() resourceSample {
	r := resourceSample{busy: -1}
	if m, err := mem.VirtualMemory(); err == nil {
		r.total, r.available = m.Total, m.Available
		applyCgroupMemory(&r)
	}
	if times, err := cpu.Times(false); err == nil && len(times) > 0 {
		now := times[0]
		if s.previous != nil {
			// Guest times on Linux are already included in user/nice.
			totalTime := func(t cpu.TimesStat) float64 {
				return t.User + t.System + t.Nice + t.Idle + t.Iowait + t.Irq + t.Softirq + t.Steal
			}
			total := totalTime(now) - totalTime(*s.previous)
			idle := now.Idle - s.previous.Idle + now.Iowait - s.previous.Iowait
			if total > 0 && idle >= 0 && idle <= total {
				r.busy = 1 - idle/total
			}
		}
		s.previous = &now
	}
	return r
}

// Memory estimates guide admission; they are not hard limits for arbitrary
// workbooks. Running files finish normally when the limit is reduced.
func (s *resourceScheduler) target(r resourceSample) int {
	if s.manual {
		return s.ceiling
	}
	ceiling := s.ceiling
	if r.total > 0 {
		// G3240 / 4 GiB baseline: at most two file tasks per phase.
		if r.total <= 4<<30 {
			ceiling = min(ceiling, 2)
		}
		reserve := max(uint64(512<<20), r.total/5)
		cost := s.cost
		if cost == 0 {
			cost = 256 << 20
		}
		extra := uint64(0)
		if r.available > reserve {
			extra = (r.available - reserve) / cost
		}
		// Available memory excludes current workers; budget only new slots.
		ceiling = min(ceiling, max(1, s.active+int(extra)))
		if r.available < reserve {
			ceiling = 1
		}
	} else {
		// Failed sampling never authorizes additional parallel work.
		return min(s.limit, 2)
	}
	n := s.limit
	// Start XLS conversion gently on the reference machine, then allow the
	// second CPU to participate once a real idle interval has been sampled.
	if s.last.IsZero() && s.name == "CONVERT_WORKERS" && r.total <= 4<<30 {
		return min(1, ceiling)
	}
	if r.busy >= 0 && r.busy < .85 {
		n++
	}
	// High CPU usage may be our own work. Do not oscillate by throttling
	// workers solely because they successfully saturated their processors.
	return max(1, min(n, ceiling))
}

func (s *resourceScheduler) refresh(now time.Time) {
	if !s.last.IsZero() && now.Sub(s.last) < 2*time.Second {
		return
	}
	r := resourceSample{busy: -1}
	if !s.manual && s.probe != nil {
		r = s.probe()
	}
	n := s.target(r)
	if s.last.IsZero() || n != s.limit {
		log.Printf("资源调度：阶段=%s 逻辑CPU=%d 可用执行槽=%d 内存=%dMiB 可用=%dMiB CPU忙碌=%.0f%% 并发=%d 上限=%d 手动=%t", s.name, runtime.NumCPU(), runtime.GOMAXPROCS(0), r.total>>20, r.available>>20, r.busy*100, n, s.ceiling, s.manual)
	}
	s.limit, s.last = n, now
}

func (s *resourceScheduler) acquire(ctx context.Context) error {
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		s.mu.Lock()
		s.refresh(time.Now())
		if s.active < s.limit {
			s.active++
			s.peak = max(s.peak, s.active)
			s.mu.Unlock()
			return nil
		}
		changed := s.changed
		s.mu.Unlock()
		timer := time.NewTimer(2 * time.Second)
		select {
		case <-ctx.Done():
			timer.Stop()
			return ctx.Err()
		case <-changed:
			timer.Stop()
		case <-timer.C:
		}
	}
}

func (s *resourceScheduler) peakWorkers() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.peak
}

func (s *resourceScheduler) release() {
	s.mu.Lock()
	s.active--
	if s.changed != nil {
		close(s.changed)
		s.changed = make(chan struct{})
	}
	s.mu.Unlock()
}

func applyCgroupMemory(r *resourceSample) {
	if runtime.GOOS != "linux" || r.total == 0 {
		return
	}
	for _, paths := range [][2]string{
		{"/sys/fs/cgroup/memory.max", "/sys/fs/cgroup/memory.current"},
		{"/sys/fs/cgroup/memory/memory.limit_in_bytes", "/sys/fs/cgroup/memory/memory.usage_in_bytes"},
	} {
		limit, ok := readUintFile(paths[0])
		if !ok || limit == 0 || limit >= r.total {
			continue
		}
		r.total = limit
		if used, ok := readUintFile(paths[1]); ok {
			if limit > used {
				r.available = min(r.available, limit-used)
			} else {
				r.available = 0
			}
		} else {
			r.available = min(r.available, limit)
		}
		return
	}
}

func readUintFile(path string) (uint64, bool) {
	data, err := os.ReadFile(path)
	if err != nil {
		return 0, false
	}
	val, err := strconv.ParseUint(strings.TrimSpace(string(data)), 10, 64)
	if err != nil {
		return 0, false
	}
	return val, true
}

// adaptiveMemoryLimit 为主进程和文件处理子进程计算各自的 Go 运行时软内存上限。
func adaptiveMemoryLimit(total uint64, isWorker bool) int64 {
	if total == 0 {
		return 0
	}
	if isWorker {
		switch {
		case total <= 4<<30:
			return 256 << 20
		case total <= 8<<30:
			return 384 << 20
		default:
			return 512 << 20
		}
	}
	switch {
	case total <= 4<<30:
		return 384 << 20
	case total <= 8<<30:
		return 768 << 20
	default:
		return 0
	}
}

// ApplyAdaptiveMemoryLimit 在用户未显式指定 GOMEMLIMIT 时，按物理内存总量或容器上限设置 Go 运行时软内存上限。
func ApplyAdaptiveMemoryLimit(isWorker bool) int64 {
	if os.Getenv("GOMEMLIMIT") != "" {
		return 0
	}
	var sample resourceSample
	if m, err := mem.VirtualMemory(); err == nil {
		sample.total, sample.available = m.Total, m.Available
		applyCgroupMemory(&sample)
	}
	limit := adaptiveMemoryLimit(sample.total, isWorker)
	if limit > 0 {
		debug.SetMemoryLimit(limit)
	}
	return limit
}
