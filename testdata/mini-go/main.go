package main

import (
	"fmt"

	"example.com/minigo/calc"
)

func main() {
	engine := calc.NewEngine(2)
	total := computeBatch(engine, []int{3, 5, 8})
	fmt.Println(total)
}

func computeBatch(e *calc.Engine, vals []int) int {
	sum := 0
	for _, v := range vals {
		if v%2 == 0 {
			sum += e.Scale(v)
		} else {
			sum += e.Add(v, 1)
		}
	}
	return sum
}
