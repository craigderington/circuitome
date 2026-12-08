package telemetry

import (
	"sort"
	"sync"

	"github.com/cartograph/cartograph/pkg/graph"
)

// DefaultRingCapacity stores 60 seconds of telemetry snapshots at 20 Hz.
const DefaultRingCapacity = 1200

// RingBuffer is a thread-safe fixed-capacity circular buffer of
// RuntimePulseBatch frames indexed by TimestampMs for live tailing and
// historical time-travel scrubbing.
type RingBuffer struct {
	mu     sync.RWMutex
	frames []graph.RuntimePulseBatch
	cap    int
	head   int
	count  int
}

// NewRingBuffer creates a RingBuffer with the given frame capacity.
// Non-positive capacities default to DefaultRingCapacity (1200 frames).
func NewRingBuffer(capacity int) *RingBuffer {
	if capacity <= 0 {
		capacity = DefaultRingCapacity
	}
	return &RingBuffer{
		frames: make([]graph.RuntimePulseBatch, capacity),
		cap:    capacity,
	}
}

// Push appends a deep copy of batch into the circular buffer, evicting the
// oldest frame when at capacity.
func (r *RingBuffer) Push(batch graph.RuntimePulseBatch) {
	copied := cloneBatch(batch)

	r.mu.Lock()
	r.frames[r.head] = copied
	r.head = (r.head + 1) % r.cap
	if r.count < r.cap {
		r.count++
	}
	r.mu.Unlock()
}

// Latest returns a deep copy of the most recently pushed frame, or false if empty.
func (r *RingBuffer) Latest() (graph.RuntimePulseBatch, bool) {
	r.mu.RLock()
	defer r.mu.RUnlock()

	if r.count == 0 {
		return graph.RuntimePulseBatch{}, false
	}
	return cloneBatch(r.atLocked(r.count - 1)), true
}

// Seek returns a deep copy of the closest buffered frame with
// TimestampMs <= timestampMs. If timestampMs is earlier than the oldest frame,
// Seek falls back to the oldest buffered frame. Returns false when empty.
func (r *RingBuffer) Seek(timestampMs int64) (graph.RuntimePulseBatch, bool) {
	r.mu.RLock()
	defer r.mu.RUnlock()

	if r.count == 0 {
		return graph.RuntimePulseBatch{}, false
	}
	if timestampMs < r.atLocked(0).TimestampMs {
		return cloneBatch(r.atLocked(0)), true
	}
	if timestampMs >= r.atLocked(r.count-1).TimestampMs {
		return cloneBatch(r.atLocked(r.count - 1)), true
	}

	// Find first frame strictly greater than timestampMs; the preceding frame
	// is the closest frame with TimestampMs <= timestampMs.
	firstGreater := sort.Search(r.count, func(i int) bool {
		return r.atLocked(i).TimestampMs > timestampMs
	})
	if firstGreater == 0 {
		return cloneBatch(r.atLocked(0)), true
	}
	return cloneBatch(r.atLocked(firstGreater - 1)), true
}

// Slice returns deep copies of buffered frames within [fromMs, toMs] ordered
// oldest-to-newest. When both fromMs == 0 and toMs == 0, all buffered frames
// are returned. A zero toMs with positive fromMs leaves the upper bound open.
func (r *RingBuffer) Slice(fromMs, toMs int64) []graph.RuntimePulseBatch {
	r.mu.RLock()
	defer r.mu.RUnlock()

	if r.count == 0 {
		return []graph.RuntimePulseBatch{}
	}
	if fromMs == 0 && toMs == 0 {
		out := make([]graph.RuntimePulseBatch, r.count)
		for i := 0; i < r.count; i++ {
			out[i] = cloneBatch(r.atLocked(i))
		}
		return out
	}
	if toMs > 0 && fromMs > toMs {
		return []graph.RuntimePulseBatch{}
	}

	out := make([]graph.RuntimePulseBatch, 0, r.count)
	for i := 0; i < r.count; i++ {
		frame := r.atLocked(i)
		if fromMs > 0 && frame.TimestampMs < fromMs {
			continue
		}
		if toMs > 0 && frame.TimestampMs > toMs {
			continue
		}
		out = append(out, cloneBatch(frame))
	}
	return out
}

// Bounds returns the oldest timestamp, newest timestamp, and number of frames
// currently stored in the ring buffer.
func (r *RingBuffer) Bounds() (fromMs, toMs int64, count int) {
	r.mu.RLock()
	defer r.mu.RUnlock()

	if r.count == 0 {
		return 0, 0, 0
	}
	return r.atLocked(0).TimestampMs, r.atLocked(r.count - 1).TimestampMs, r.count
}

// Cap returns the maximum frame capacity of the ring buffer.
func (r *RingBuffer) Cap() int {
	return r.cap
}

func (r *RingBuffer) atLocked(logicalIdx int) graph.RuntimePulseBatch {
	start := (r.head - r.count + r.cap) % r.cap
	return r.frames[(start+logicalIdx)%r.cap]
}

func cloneBatch(b graph.RuntimePulseBatch) graph.RuntimePulseBatch {
	out := graph.RuntimePulseBatch{
		TimestampMs: b.TimestampMs,
	}
	if b.NodeHeat != nil {
		out.NodeHeat = make(map[string]graph.NodeTelemetry, len(b.NodeHeat))
		for k, v := range b.NodeHeat {
			out.NodeHeat[k] = v
		}
	}
	if b.EdgePulses != nil {
		out.EdgePulses = make([]graph.EdgePulse, len(b.EdgePulses))
		copy(out.EdgePulses, b.EdgePulses)
	}
	return out
}
