// simple arithmetic expression evaluator
// Copyright (c) 2002-2006 Michael Niedermayer <michaelni@gmx.at>
//
// This file is part of ffmpeg-go.
//
// ffmpeg-go is free software; you can redistribute it and/or
// modify it under the terms of the GNU Lesser General Public
// License as published by the Free Software Foundation; either
// version 2.1 of the License, or (at your option) any later version.
//
// ffmpeg-go is distributed in the hope that it will be useful,
// but WITHOUT ANY WARRANTY; without even the implied warranty of
// MERCHANTABILITY or FITNESS FOR A PARTICULAR PURPOSE.  See the GNU
// Lesser General Public License for more details.

// Ported to Go from libavutil/eval.c and libavutil/sfc64.h in FFmpeg 9.1.

// Package eval calculates the arithmetic expressions that users write in options, such as "(in_w-200)/2".
package eval

import (
	"errors"
	"fmt"
	"math"
	"math/bits"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/avsuite-go/ffmpeg/internal/libm"
)

const (
	maxDepth  = 100 // The largest depth of an expression.
	variables = 10  // The number of variables for the functions st and ld.
)

// Expression is an expression that is ready for calculations. It keeps the values of the functions st and
// random between two calculations. Thus only one goroutine can use it at the same time.
type Expression struct {
	root      *node
	stored    [variables]float64
	random    [variables]generator
	constants []float64
	functions []Function
	context   any
	used      map[string]bool
}

// Uses tells if the expression contains at least one of some constants.
//
// Parameters:
//   - names: the names of the constants.
func (e *Expression) Uses(names ...string) bool {
	return slices.ContainsFunc(names, func(name string) bool { return e.used[name] })
}

// Function is a function that a program adds to the expressions.
type Function struct {
	Name string
	// Parameters is the number of parameters, from 0 to 2.
	Parameters int
	// Call calculates the function. The parameter context comes from [Expression.EvalWith].
	Call func(context any, a, b float64) float64
}

// node is one operation. Its result has the factor scale, which is usually 1 or -1.
type node struct {
	run        func(e *Expression, n *node) float64
	scale      float64
	index      int // The index of a constant or of a program function.
	parameters [3]*node
	depth      int
}

// eval calculates the operation.
func (n *node) eval(e *Expression) float64 { return float64(n.scale * n.run(e, n)) }

// Parse reads an expression.
//
// Parameters:
//   - text: the expression.
//   - constants: the names of the constants. [Expression.Eval] gets their values in the same order.
//   - functions: the functions that the program adds.
func Parse(text string, constants []string, functions ...Function) (*Expression, error) {
	p := parser{constants: constants, functions: functions, used: map[string]bool{}}
	p.rest = strings.Map(func(r rune) rune {
		if strings.ContainsRune(" \t\n\v\f\r", r) {
			return -1
		}
		return r
	}, text)
	root, err := p.expression()
	if err == nil && p.rest != "" {
		err = fmt.Errorf("invalid characters %q at the end", p.rest)
	}
	if err != nil {
		return nil, fmt.Errorf("expression %q: %w", text, err)
	}
	return &Expression{root: root, functions: functions, used: p.used}, nil
}

// Eval calculates the expression.
//
// Parameters:
//   - constants: the values of the constants.
func (e *Expression) Eval(constants []float64) float64 { return e.EvalWith(constants, nil) }

// EvalWith is [Expression.Eval] with a value for the functions of the program.
//
// Parameters:
//   - constants: the values of the constants.
//   - context: the first parameter of each program function.
func (e *Expression) EvalWith(constants []float64, context any) float64 {
	e.constants, e.context = constants, context
	return e.root.eval(e)
}

// Calculate reads an expression and calculates it one time.
//
// Parameters:
//   - text: the expression.
//   - names, values: the constants.
func Calculate(text string, names []string, values []float64) (float64, error) {
	e, err := Parse(text, names)
	if err != nil {
		return math.NaN(), err
	}
	v := e.Eval(values)
	if math.IsNaN(v) {
		return v, fmt.Errorf("expression %q has no value", text)
	}
	return v, nil
}

// generator is the random number generator SFC64.
type generator struct{ a, b, c, counter uint64 }

// next returns the next random number.
func (g *generator) next() uint64 {
	v := g.a + g.b + g.counter
	g.counter++
	g.a = g.b ^ g.b>>11
	g.b = g.c * 9
	g.c = bits.RotateLeft64(g.c, 24) + v
	return v
}

// nextRandom returns a random number and stores it in a variable, which is the seed for the first number.
//
// Parameters:
//   - n: the operation. Its first parameter is the index of the variable.
func (e *Expression) nextRandom(n *node) uint64 {
	index := variable(n.parameters[0].eval(e))
	g := &e.random[index]
	if g.counter == 0 {
		seed := uint64(0)
		if v := e.stored[index]; !math.IsNaN(v) {
			seed = uint64(v)
		}
		*g = generator{seed, seed, seed, 1}
		for range 12 {
			g.next()
		}
	}
	v := g.next()
	e.stored[index] = float64(v)
	return v
}

// variable converts a number to the index of a variable.
func variable(v float64) int {
	if !(v > 0) {
		return 0
	}
	return int(min(v, variables-1))
}

// truth returns 1 for true and 0 for false.
func truth(v bool) float64 { return either(v, 1, 0) }

// either returns a if the condition is true, and b if not.
func either(condition bool, a, b float64) float64 {
	if condition {
		return a
	}
	return b
}

// builtin is a function of the language.
type builtin struct {
	least, most int // The permitted numbers of parameters.
	run         func(e *Expression, n *node) float64
}

// unary makes a function with one parameter.
func unary(f func(x float64) float64) builtin {
	return builtin{1, 1, func(e *Expression, n *node) float64 { return f(n.parameters[0].eval(e)) }}
}

// binary makes a function with two parameters.
func binary(f func(a, b float64) float64) builtin {
	return builtin{2, 2, func(e *Expression, n *node) float64 {
		a := n.parameters[0].eval(e)
		return f(a, n.parameters[1].eval(e))
	}}
}

// The operations that also have a sign.
var (
	add      = binary(func(a, b float64) float64 { return a + b })
	multiply = binary(func(a, b float64) float64 { return a * b })
	divide   = binary(quotient)
	power    = binary(math.Pow)
	last     = binary(func(_, b float64) float64 { return b })
)

// quotient returns a/b, or infinity with the sign of a if b is zero.
func quotient(a, b float64) float64 {
	if b != 0 {
		return a / b
	}
	return a * math.Inf(1)
}

// bitwise makes a function for the bits of two integers.
func bitwise(f func(a, b int64) int64) builtin {
	return binary(func(a, b float64) float64 {
		if math.IsNaN(a) || math.IsNaN(b) {
			return math.NaN()
		}
		return float64(f(int64(a), int64(b)))
	})
}

// builtins contains the functions of the language. It gets its contents in init, because some functions
// calculate their parameters.
var builtins map[string]builtin

func init() {
	builtins = map[string]builtin{
		"sinh": unary(math.Sinh), "cosh": unary(math.Cosh), "tanh": unary(math.Tanh),
		"sin": unary(libm.Sin), "cos": unary(libm.Cos), "tan": unary(math.Tan),
		"atan": unary(math.Atan), "asin": unary(math.Asin), "acos": unary(math.Acos),
		"exp": unary(libm.Exp), "log": unary(math.Log), "abs": unary(math.Abs),
		"floor": unary(math.Floor), "ceil": unary(math.Ceil), "trunc": unary(math.Trunc),
		"round": unary(math.Round), "sqrt": unary(math.Sqrt),
		"not":    unary(func(x float64) float64 { return truth(x == 0) }),
		"isnan":  unary(func(x float64) float64 { return truth(math.IsNaN(x)) }),
		"isinf":  unary(func(x float64) float64 { return truth(math.IsInf(x, 0)) }),
		"sgn":    unary(func(x float64) float64 { return truth(x > 0) - truth(x < 0) }),
		"time":   unary(func(float64) float64 { return float64(time.Now().UnixMicro()) * 0.000001 }),
		"squish": unary(func(x float64) float64 { return 1 / (1 + libm.Exp(4*x)) }),
		"gauss":  unary(func(x float64) float64 { return libm.Exp(-x*x/2) / math.Sqrt(2*math.Pi) }),

		"max":    binary(func(a, b float64) float64 { return either(a > b, a, b) }),
		"min":    binary(func(a, b float64) float64 { return either(a < b, a, b) }),
		"eq":     binary(func(a, b float64) float64 { return truth(a == b) }),
		"gt":     binary(func(a, b float64) float64 { return truth(a > b) }),
		"gte":    binary(func(a, b float64) float64 { return truth(a >= b) }),
		"lt":     binary(func(a, b float64) float64 { return truth(a < b) }),
		"lte":    binary(func(a, b float64) float64 { return truth(a <= b) }),
		"mod":    binary(func(a, b float64) float64 { return a - float64(math.Floor(quotient(a, b))*b) }),
		"pow":    power,
		"hypot":  binary(math.Hypot),
		"atan2":  binary(math.Atan2),
		"gcd":    binary(func(a, b float64) float64 { return float64(divisor(int64(a), int64(b))) }),
		"bitand": bitwise(func(a, b int64) int64 { return a & b }),
		"bitor":  bitwise(func(a, b int64) int64 { return a | b }),

		"if":      {2, 3, func(e *Expression, n *node) float64 { return n.choose(e, n.parameters[0].eval(e) != 0) }},
		"ifnot":   {2, 3, func(e *Expression, n *node) float64 { return n.choose(e, n.parameters[0].eval(e) == 0) }},
		"clip":    {3, 3, clip},
		"between": {3, 3, between},
		"lerp":    {3, 3, interpolate},
		"while":   {2, 2, repeat},
		"taylor":  {2, 3, taylor},
		"root":    {2, 2, root},
		"ld":      unaryState(func(e *Expression, x float64) float64 { return e.stored[variable(x)] }),
		"st":      {2, 2, store},
		"print":   {1, 2, printValue},
		"random":  {1, 1, func(e *Expression, n *node) float64 { return float64(e.nextRandom(n)) * (1.0 / math.MaxUint64) }},
		"randomi": {3, 3, randomRange},
	}
}

// Print shows a value from the function print. A program can replace it.
var Print = func(value float64) {}

// unaryState is [unary] for a function that uses the variables.
func unaryState(f func(e *Expression, x float64) float64) builtin {
	return builtin{1, 1, func(e *Expression, n *node) float64 { return f(e, n.parameters[0].eval(e)) }}
}

// divisor returns the greatest common divisor.
func divisor(a, b int64) int64 {
	for b != 0 {
		a, b = b, a%b
	}
	return max(a, -a)
}

// choose calculates the second or the third parameter.
//
// Parameters:
//   - e: the expression.
//   - first: true for the second parameter. If the third parameter does not exist, its value is zero.
func (n *node) choose(e *Expression, first bool) float64 {
	switch {
	case first:
		return n.parameters[1].eval(e)
	case n.parameters[2] != nil:
		return n.parameters[2].eval(e)
	}
	return 0
}

// three calculates all parameters of a function that has three.
func (n *node) three(e *Expression) (a, b, c float64) {
	a = n.parameters[0].eval(e)
	b = n.parameters[1].eval(e)
	return a, b, n.parameters[2].eval(e)
}

// clip is the function clip(x, low, high).
func clip(e *Expression, n *node) float64 {
	x, low, high := n.three(e)
	if math.IsNaN(x) || !(low <= high) {
		return math.NaN()
	}
	return min(max(x, low), high)
}

// between is the function between(x, low, high).
func between(e *Expression, n *node) float64 {
	x, low, high := n.three(e)
	return truth(x >= low && x <= high)
}

// interpolate is the function lerp(a, b, position).
func interpolate(e *Expression, n *node) float64 {
	a, b, position := n.three(e)
	return a + float64((b-a)*position)
}

// randomRange is the function randomi(index, low, high).
func randomRange(e *Expression, n *node) float64 {
	low, high := n.parameters[1].eval(e), n.parameters[2].eval(e)
	return low + float64((high-low)*float64(e.nextRandom(n))/math.MaxUint64)
}

// store is the function st(index, value).
func store(e *Expression, n *node) float64 {
	index := variable(n.parameters[0].eval(e))
	v := n.parameters[1].eval(e)
	e.random[index].counter = 0
	e.stored[index] = v
	return v
}

// printValue is the function print(value, level).
func printValue(e *Expression, n *node) float64 {
	v := n.parameters[0].eval(e)
	Print(v)
	return v
}

// repeat is the function while(condition, value).
func repeat(e *Expression, n *node) float64 {
	v := math.NaN()
	for n.parameters[0].eval(e) != 0 {
		v = n.parameters[1].eval(e)
	}
	return v
}

// taylor is the function taylor(expression, x, index). It calculates a Taylor series.
func taylor(e *Expression, n *node) float64 {
	term, sum := 1.0, 0.0
	x, index := n.parameters[1].eval(e), 0
	if n.parameters[2] != nil {
		index = variable(n.parameters[2].eval(e))
	}
	defer func(old float64) { e.stored[index] = old }(e.stored[index])
	for i := range 1000 {
		before := sum
		e.stored[index] = float64(i)
		v := n.parameters[0].eval(e)
		sum += float64(term * v)
		if sum == before && v != 0 {
			break
		}
		term *= x / float64(i+1)
	}
	return sum
}

// root is the function root(expression, maximum). It looks for a value of the variable 0 that makes the
// expression zero.
func root(e *Expression, n *node) float64 {
	low, high := -1.0, -1.0
	lowValue, highValue := -math.MaxFloat64, math.MaxFloat64
	defer func(old float64) { e.stored[0] = old }(e.stored[0])
	maximum := n.parameters[1].eval(e)
	for i := -1; i < 1024; i++ {
		x := float64(bits.Reverse8(uint8(i))) * maximum / 255
		if i >= 255 {
			x = maximum * math.Pow(0.9, float64(i-255))
			if i&1 != 0 {
				x = -x
			}
			if i&2 != 0 {
				x += low
			} else {
				x += high
			}
		}
		e.stored[0] = x
		v := n.parameters[0].eval(e)
		if v <= 0 && v > lowValue {
			low, lowValue = x, v
		}
		if v >= 0 && v < highValue {
			high, highValue = x, v
		}
		if low >= 0 && high >= 0 {
			low, high = bisect(e, n.parameters[0], low, high)
			break
		}
	}
	if -lowValue < highValue {
		return low
	}
	return high
}

// bisect makes the range that contains a root smaller.
//
// Parameters:
//   - e: the expression.
//   - f: the function of the variable 0.
//   - low, high: the points where the function is negative and positive.
func bisect(e *Expression, f *node, low, high float64) (float64, float64) {
	for range 1000 {
		x := (low + high) * 0.5
		if x == low || x == high {
			break
		}
		e.stored[0] = x
		v := f.eval(e)
		if math.IsNaN(v) {
			return v, v
		}
		if v <= 0 {
			low = x
		}
		if v >= 0 {
			high = x
		}
	}
	return low, high
}

// parser reads the text of an expression.
type parser struct {
	rest      string
	constants []string
	functions []Function
	used      map[string]bool // The constants in the expression.
	depth     int
}

// isNameByte tells if a byte can be a part of a name.
func isNameByte(c byte) bool {
	return c >= '0' && c <= '9' || c|0x20 >= 'a' && c|0x20 <= 'z' || c == '_'
}

// accept removes a character from the start of the text, if it is there.
//
// Parameters:
//   - characters: the permitted characters.
//
// The result is the character, or zero.
func (p *parser) accept(characters string) byte {
	if p.rest == "" || strings.IndexByte(characters, p.rest[0]) < 0 {
		return 0
	}
	c := p.rest[0]
	p.rest = p.rest[1:]
	return c
}

// join makes an operation with two parameters.
//
// Parameters:
//   - operation: the function for the operation.
//   - a, b: the parameters.
func join(operation builtin, a, b *node) (*node, error) {
	n := &node{run: operation.run, scale: 1, parameters: [3]*node{a, b}, depth: max(a.depth, b.depth) + 1}
	if n.depth > maxDepth {
		return nil, errors.New("too complex")
	}
	return n, nil
}

// chain reads operations that have the same priority.
//
// Parameters:
//   - next: the function that reads one parameter of an operation.
//   - operator: the function that removes the operator from the text. It returns nil if there is none.
func (p *parser) chain(next func() (*node, error), operator func() *builtin) (*node, error) {
	left, err := next()
	for err == nil {
		operation := operator()
		if operation == nil {
			break
		}
		var right *node
		if right, err = next(); err == nil {
			left, err = join(*operation, left, right)
		}
	}
	return left, err
}

// expression reads a full expression. The character ";" separates parts of which the last one is the result.
func (p *parser) expression() (*node, error) {
	if p.depth++; p.depth > maxDepth {
		return nil, errors.New("too complex")
	}
	defer func() { p.depth-- }()
	return p.chain(p.sum, func() *builtin {
		if p.accept(";") != 0 {
			return &last
		}
		return nil
	})
}

// sum reads additions and subtractions. The sign is a part of the next number.
func (p *parser) sum() (*node, error) {
	return p.chain(p.product, func() *builtin {
		if p.rest != "" && (p.rest[0] == '+' || p.rest[0] == '-') {
			return &add
		}
		return nil
	})
}

// product reads multiplications and divisions.
func (p *parser) product() (*node, error) {
	return p.chain(p.factor, func() *builtin {
		switch p.accept("*/") {
		case '*':
			return &multiply
		case '/':
			return &divide
		}
		return nil
	})
}

// factor reads powers. A sign before the first number applies to the result.
func (p *parser) factor() (*node, error) {
	left, sign, err := p.signed()
	for err == nil && p.accept("^") != 0 {
		var right *node
		var rightSign float64
		if right, rightSign, err = p.signed(); err == nil {
			right.scale *= rightSign
			left, err = join(power, left, right)
		}
	}
	if err != nil {
		return nil, err
	}
	left.scale *= sign
	return left, nil
}

// signed reads a sign and a number or a function.
func (p *parser) signed() (*node, float64, error) {
	sign := 1.0
	// A minus sign is a part of a number in decibels. The value -3dB is not the same as -(3dB).
	if _, rest := ScanFloat(p.rest); !strings.HasPrefix(p.rest, "-") || rest == p.rest || !strings.HasPrefix(rest, "dB") {
		if p.accept("+-") == '-' {
			sign = -1
		}
	}
	n, err := p.primary()
	return n, sign, err
}

// value makes an operation that returns a number.
func value(v float64) *node {
	return &node{scale: v, run: func(*Expression, *node) float64 { return 1 }}
}

// name returns the name at the start of the text.
func (p *parser) name() string {
	end := 0
	for end < len(p.rest) && isNameByte(p.rest[end]) {
		end++
	}
	return p.rest[:end]
}

// primary reads a number, a constant, a function or an expression in parentheses.
func (p *parser) primary() (*node, error) {
	if v, rest := ParseNumber(p.rest); rest != p.rest {
		p.rest = rest
		return value(v), nil
	}
	name := p.name()
	for i, constant := range p.constants {
		if constant == name {
			p.rest = p.rest[len(name):]
			p.used[constant] = true
			return &node{scale: 1, index: i, run: func(e *Expression, n *node) float64 { return e.constants[n.index] }}, nil
		}
	}
	if v, ok := map[string]float64{"E": math.E, "PI": math.Pi, "PHI": math.Phi, "QP2LAMBDA": 118}[name]; ok {
		p.rest = p.rest[len(name):]
		return value(v), nil
	}
	start := p.rest
	p.rest = p.rest[len(name):]
	if p.accept("(") == 0 {
		return nil, fmt.Errorf("undefined constant or missing '(' in %q", start)
	}
	n := &node{scale: 1}
	count := 0
	for ok := true; ok; ok = count < len(n.parameters) && p.accept(",") != 0 {
		parameter, err := p.expression()
		if err != nil {
			return nil, err
		}
		n.parameters[count] = parameter
		n.depth = max(n.depth, parameter.depth+1)
		count++
	}
	if p.accept(")") == 0 {
		return nil, fmt.Errorf("missing ')' or too many parameters in %q", start)
	}
	if name == "" && count == 1 {
		return n.parameters[0], nil
	}
	if n.depth > maxDepth {
		return nil, errors.New("too complex")
	}
	f, ok := builtins[name]
	if !ok {
		f, ok = p.programFunction(n, name)
	}
	if !ok {
		return nil, fmt.Errorf("unknown function in %q", start)
	}
	if count < f.least || count > f.most {
		return nil, fmt.Errorf("wrong number of parameters in %q", start)
	}
	n.run = f.run
	return n, nil
}

// programFunction looks for a function that the program added.
//
// Parameters:
//   - n: the operation. It gets the index of the function.
//   - name: the name of the function.
func (p *parser) programFunction(n *node, name string) (builtin, bool) {
	for i, f := range p.functions {
		if f.Name == name {
			n.index = i
			return builtin{max(f.Parameters, 1), max(f.Parameters, 1), func(e *Expression, n *node) float64 {
				a, b := n.parameters[0].eval(e), 0.0
				if n.parameters[1] != nil {
					b = n.parameters[1].eval(e)
				}
				return e.functions[n.index].Call(e.context, a, b)
			}}, true
		}
	}
	return builtin{}, false
}

// prefixes gives the exponent for 10 of each SI prefix.
var prefixes = map[byte]int{
	'y': -24, 'z': -21, 'a': -18, 'f': -15, 'p': -12, 'n': -9, 'u': -6, 'm': -3, 'c': -2, 'd': -1, 'h': 2,
	'k': 3, 'K': 3, 'M': 6, 'G': 9, 'T': 12, 'P': 15, 'E': 18, 'Z': 21, 'Y': 24,
}

// ParseNumber reads a number from the start of a text. The number can have an SI prefix such as "k" or "Mi",
// the unit "B" for bytes, which multiplies by 8, or the unit "dB".
//
// Parameters:
//   - s: the text.
//
// The results are the number and the remaining text, which is s if there is no number.
func ParseNumber(s string) (float64, string) {
	v, rest := ScanFloat(s)
	if rest == s {
		return 0, s
	}
	if after, ok := strings.CutPrefix(rest, "dB"); ok {
		return math.Pow(10, v/20), after
	}
	if rest != "" {
		if exponent := prefixes[rest[0]]; exponent != 0 {
			rest = rest[1:]
			if after, ok := strings.CutPrefix(rest, "i"); ok {
				rest = after
				v *= math.Pow(2, float64(exponent)*10/3)
			} else {
				scale, _ := strconv.ParseFloat("1e"+strconv.Itoa(exponent), 64)
				v *= scale
			}
		}
	}
	if after, ok := strings.CutPrefix(rest, "B"); ok {
		return v * 8, after
	}
	return v, rest
}

// ScanFloat reads a number without a unit. It is strtod in C.
//
// Parameters and results: refer to [ParseNumber].
func ScanFloat(s string) (float64, string) {
	end := 0
	skip := func(accept func(c byte) bool) bool {
		start := end
		for end < len(s) && accept(s[end]) {
			end++
		}
		return end > start
	}
	digit := func(c byte) bool { return c >= '0' && c <= '9' }
	if end < len(s) && (s[end] == '+' || s[end] == '-') {
		end++
	}
	lower := strings.ToLower(s[end:min(end+8, len(s))])
	for _, word := range []string{"infinity", "inf", "nan"} {
		if strings.HasPrefix(lower, word) {
			v, _ := strconv.ParseFloat(s[:end]+word[:3], 64)
			return v, s[end+len(word):]
		}
	}
	if end == 0 && strings.HasPrefix(lower, "0x") {
		end = 2
		if skip(func(c byte) bool { return digit(c) || c|0x20 >= 'a' && c|0x20 <= 'f' }) {
			v, _ := strconv.ParseUint(s[2:end], 16, 64)
			return float64(v), s[end:]
		}
		return 0, s[1:]
	}
	digits := skip(digit)
	if end < len(s) && s[end] == '.' {
		end++
		digits = skip(digit) || digits
	}
	if !digits {
		return 0, s
	}
	number := end
	if end < len(s) && s[end]|0x20 == 'e' {
		end++
		if end < len(s) && (s[end] == '+' || s[end] == '-') {
			end++
		}
		if skip(digit) {
			number = end
		}
	}
	v, _ := strconv.ParseFloat(s[:number], 64) // A number that is too large becomes infinity.
	return v, s[number:]
}
