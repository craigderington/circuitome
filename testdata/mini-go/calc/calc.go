package calc

// Operator defines a minimal math interface.
type Operator interface {
	Scale(x int) int
}

// Engine applies arithmetic operations with a fixed factor.
type Engine struct {
	Factor int
}

// NewEngine constructs an Engine with a positive factor.
func NewEngine(factor int) *Engine {
	if factor <= 0 {
		factor = 1
	}
	return &Engine{Factor: factor}
}

// Scale multiplies x by the engine factor.
func (e *Engine) Scale(x int) int {
	return multiply(x, e.Factor)
}

// Add returns the sum of a and b.
func (e *Engine) Add(a, b int) int {
	return a + b
}

func multiply(a, b int) int {
	return a * b
}
