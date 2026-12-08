package tui

import (
	"math"
	"strings"
)

var sparkBlocks = []rune{'▁', '▂', '▃', '▄', '▅', '▆', '▇', '█'}

// RenderSparkline renders a fixed-width Unicode block sparkline for a time series.
// When len(values) > width, it renders the most recent width samples.
// When len(values) < width, it left-pads with baseline bars so recent samples align right.
func RenderSparkline(values []float64, width int) string {
	if width <= 0 {
		return ""
	}
	if len(values) == 0 {
		return strings.Repeat(string(sparkBlocks[0]), width)
	}

	window := values
	if len(window) > width {
		window = window[len(window)-width:]
	}

	maxVal := 0.0
	for _, v := range window {
		if math.IsNaN(v) || math.IsInf(v, 0) || v < 0 {
			continue
		}
		if v > maxVal {
			maxVal = v
		}
	}

	var b strings.Builder
	b.Grow(width * 3) // UTF-8 block chars are 3 bytes each

	pad := width - len(window)
	for i := 0; i < pad; i++ {
		b.WriteRune(sparkBlocks[0])
	}

	if maxVal == 0 {
		for range window {
			b.WriteRune(sparkBlocks[0])
		}
		return b.String()
	}

	maxIdx := float64(len(sparkBlocks) - 1)
	for _, v := range window {
		if math.IsNaN(v) || math.IsInf(v, 0) || v <= 0 {
			b.WriteRune(sparkBlocks[0])
			continue
		}
		norm := v / maxVal
		if norm > 1 {
			norm = 1
		}
		idx := int(math.Round(norm * maxIdx))
		if idx < 0 {
			idx = 0
		}
		if idx >= len(sparkBlocks) {
			idx = len(sparkBlocks) - 1
		}
		b.WriteRune(sparkBlocks[idx])
	}

	return b.String()
}
