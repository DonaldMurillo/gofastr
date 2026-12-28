package main

import (
	"errors"
	"fmt"
	"iter"

	"slices"
	"strconv"
	"strings"

	"github.com/DonaldMurillo/gofastr/framework/experimental/canvas/board"
	"github.com/DonaldMurillo/gofastr/internal/lazyre"
)

// flow is a workflow: the steps on the board and the wires between them. It is
// kept in the page's address and nowhere else.
type flow struct {
	Steps []step
	Wires []wire
}

type step struct {
	ID     int
	Kind   string
	X, Y   int
	Choice int
}

type wire struct {
	From int
	Out  string
	To   int
}

// stepKind is a kind of step: what it is called, what it asks and where an
// order leaves it.
type stepKind struct {
	Name, Label, Icon string
	Ask               string
	Choices           []string
	First             bool
	Outs              []string
}

var stepKinds = []stepKind{
	{Name: "order", Label: "New order", Icon: "shopping-cart", Ask: "From", Choices: []string{"The shop", "The phone"}, First: true, Outs: []string{"next"}},
	{Name: "if", Label: "Is it large?", Icon: "git-branch", Ask: "Over", Choices: []string{"$50", "$100", "$200"}, Outs: []string{"yes", "no"}},
	{Name: "wait", Label: "Wait", Icon: "clock", Ask: "For", Choices: []string{"1 hour", "1 day", "1 week"}, Outs: []string{"next"}},
	{Name: "mail", Label: "Send an email", Icon: "mail", Ask: "To", Choices: []string{"The buyer", "The warehouse", "Accounts"}, Outs: []string{"next"}},
	{Name: "chat", Label: "Post a message", Icon: "message-square", Ask: "In", Choices: []string{"#sales", "#support"}, Outs: []string{"next"}},
	{Name: "sheet", Label: "Add a row", Icon: "table", Ask: "In", Choices: []string{"Orders", "Large orders"}, Outs: []string{"next"}},
}

func kindOf(name string) (stepKind, bool) {
	i := slices.IndexFunc(stepKinds, func(k stepKind) bool { return k.Name == name })
	if i < 0 {
		return stepKind{}, false
	}
	return stepKinds[i], true
}

const (
	maxSteps = 24
	maxWires = 48
)

const startFlow = "order1-40-200_if2-340-200-1_chat3-640-40_mail4-640-200-1_mail5-640-360~1next2_2yes3_2yes4_2no5"

var (
	stepText = lazyre.Pattern{Expr: `^([a-z]+)([1-9][0-9]{0,2})-(-?[0-9]{1,4})-(-?[0-9]{1,4})(?:-([0-9]))?$`}
	wireText = lazyre.Pattern{Expr: `^([1-9][0-9]{0,2})([a-z]+)([1-9][0-9]{0,2})$`}
)

// noWires stands for the wires of a flow without any. An app that turns an
// address into a link can leave out a "~" at its end.
const noWires = "none"

// String is the flow as the address holds it: steps, "~", wires.
func (f flow) String() string {
	var steps, wires []string
	for _, s := range f.Steps {
		text := fmt.Sprintf("%s%d-%d-%d", s.Kind, s.ID, s.X, s.Y)
		if s.Choice > 0 {
			text += "-" + strconv.Itoa(s.Choice)
		}
		steps = append(steps, text)
	}
	for _, w := range f.Wires {
		wires = append(wires, fmt.Sprintf("%d%s%d", w.From, w.Out, w.To))
	}
	if len(wires) == 0 {
		wires = []string{noWires}
	}
	return strings.Join(steps, "_") + "~" + strings.Join(wires, "_")
}

var errNoFlow = errors.New("this is not a workflow")

// readFlow reads what String wrote. Anyone can write an address, so it takes
// only a flow that the board could have made, as String would write it.
func readFlow(text string) (flow, error) {
	steps, wires, _ := strings.Cut(text, "~")
	if wires == noWires {
		wires = ""
	}
	var f flow
	for part := range split(steps) {
		m := stepText.FindStringSubmatch(part)
		if m == nil {
			return flow{}, errNoFlow
		}
		s := step{Kind: m[1], ID: atoi(m[2]), X: atoi(m[3]), Y: atoi(m[4]), Choice: atoi(m[5])}
		if err := f.add(s); err != nil {
			return flow{}, err
		}
	}
	for part := range split(wires) {
		m := wireText.FindStringSubmatch(part)
		if m == nil {
			return flow{}, errNoFlow
		}
		if err := f.connect(wire{From: atoi(m[1]), Out: m[2], To: atoi(m[3])}); err != nil {
			return flow{}, err
		}
	}
	if f.String() != text {
		return flow{}, errNoFlow
	}
	return f, nil
}

// split gives one part at a time, so that a long text costs no more than the
// parts before the first bad one.
func split(text string) iter.Seq[string] {
	if text == "" {
		return func(func(string) bool) {}
	}
	return strings.SplitSeq(text, "_")
}

// idOf reads a number that the page wrote into a request, and is -1 for text it
// would not write.
func idOf(text string) int {
	n, err := strconv.Atoi(text)
	if err != nil || strconv.Itoa(n) != text {
		return -1
	}
	return n
}

func atoi(digits string) int {
	n, _ := strconv.Atoi(digits)
	return n
}

func (f *flow) step(id int) *step {
	i := slices.IndexFunc(f.Steps, func(s step) bool { return s.ID == id })
	if i < 0 {
		return nil
	}
	return &f.Steps[i]
}

func (f *flow) add(s step) error {
	kind, ok := kindOf(s.Kind)
	switch {
	case !ok || s.Choice >= len(kind.Choices) || abs(s.X) > board.Limit || abs(s.Y) > board.Limit || f.step(s.ID) != nil:
		return errNoFlow
	case len(f.Steps) == maxSteps:
		return fmt.Errorf("a workflow here has %d steps at most", maxSteps)
	}
	f.Steps = append(f.Steps, s)
	return nil
}

// connect adds a wire if an order can follow it.
func (f *flow) connect(w wire) error {
	from, to := f.step(w.From), f.step(w.To)
	if from == nil || to == nil {
		return errors.New("that step is gone")
	}
	fromKind, _ := kindOf(from.Kind)
	toKind, _ := kindOf(to.Kind)
	switch {
	case toKind.First || !slices.Contains(fromKind.Outs, w.Out):
		return errors.New("nothing goes there")
	case slices.Contains(f.Wires, w):
		return errors.New("those two are connected already")
	case f.reaches(w.To, w.From):
		return errors.New("an order would go round forever")
	case len(f.Wires) == maxWires:
		return fmt.Errorf("a workflow here has %d wires at most", maxWires)
	}
	f.Wires = append(f.Wires, w)
	return nil
}

// reaches reports whether an order at one step can get to another. It looks at
// each step once: 24 steps can have many thousands of ways between two of them.
func (f *flow) reaches(from, to int) bool {
	seen, next := map[int]bool{from: true}, []int{from}
	for len(next) > 0 && !seen[to] {
		at := next[0]
		next = next[1:]
		for _, w := range f.Wires {
			if w.From == at && !seen[w.To] {
				seen[w.To] = true
				next = append(next, w.To)
			}
		}
	}
	return seen[to]
}

// name is what a step is called: its kind, and a number from the second of a
// kind on.
func (f *flow) name(id int) string {
	kind, _ := kindOf(f.step(id).Kind)
	n := 0
	for _, s := range f.Steps {
		if s.Kind == kind.Name {
			n++
		}
		if s.ID == id {
			break
		}
	}
	if n == 1 {
		return kind.Label
	}
	return kind.Label + " " + strconv.Itoa(n)
}

// startAgain is the first workflow with numbers that no step here has. A move of
// a step here can still be on its way, and would move the new one of its number.
func (f *flow) startAgain() flow {
	first, _ := readFlow(startFlow)
	for slices.ContainsFunc(first.Steps, func(s step) bool { return f.step(s.ID) != nil }) {
		for i := range first.Steps {
			first.Steps[i].ID++
		}
		for i := range first.Wires {
			first.Wires[i].From++
			first.Wires[i].To++
		}
	}
	return first
}

func (f *flow) remove(id int) {
	f.Steps = slices.DeleteFunc(f.Steps, func(s step) bool { return s.ID == id })
	f.Wires = slices.DeleteFunc(f.Wires, func(w wire) bool { return w.From == id || w.To == id })
}

// inOrder lists the steps so that every wire goes forward, with the column of
// each: one more than the furthest step before it.
func (f *flow) inOrder() (order []*step, column map[int]int) {
	column = map[int]int{}
	waits := map[int]int{}
	for _, w := range f.Wires {
		waits[w.To]++
	}
	for i := range f.Steps {
		if waits[f.Steps[i].ID] == 0 {
			order = append(order, &f.Steps[i])
		}
	}
	for i := 0; i < len(order); i++ {
		for _, w := range f.Wires {
			if w.From != order[i].ID {
				continue
			}
			column[w.To] = max(column[w.To], column[w.From]+1)
			if waits[w.To]--; waits[w.To] == 0 {
				order = append(order, f.step(w.To))
			}
		}
	}
	return order, column
}

// tidy puts the steps in columns, left to right in the order they run.
func (f *flow) tidy() {
	order, column := f.inOrder()
	rows := map[int]int{}
	for _, s := range order {
		s.X, s.Y = 40+300*column[s.ID], 40+160*rows[column[s.ID]]
		rows[column[s.ID]]++
	}
}

// place is where a new step goes: the first free spot of three columns, from
// the top down.
func (f *flow) place() (x, y int) {
	for i := 0; ; i++ {
		x, y = 40+300*(i%3), 40+160*(i/3)
		taken := slices.ContainsFunc(f.Steps, func(s step) bool { return abs(s.X-x) < 240 && abs(s.Y-y) < 140 })
		if !taken {
			return x, y
		}
	}
}

func abs(n int) int { return max(n, -n) }

// sampleOrders are the amounts of the orders that Run sends through.
var sampleOrders = []int{18, 24, 31, 35, 42, 48, 55, 63, 70, 84, 95, 99, 110, 125, 140, 180, 220, 260, 340, 500}

var largeOver = []int{50, 100, 200}

// run sends the sample orders through and counts the ones on each wire. A step
// passes an order down every wire of the port it leaves by, and passes it once,
// however many wires it came by.
func (f *flow) run() []int {
	counts := make([]int, len(f.Wires))
	order, _ := f.inOrder()
	at := map[int][]bool{}
	for _, s := range order {
		kind, _ := kindOf(s.Kind)
		at[s.ID] = make([]bool, len(sampleOrders))
		for n, amount := range sampleOrders {
			at[s.ID][n] = kind.First || slices.ContainsFunc(f.Wires, func(w wire) bool { return w.To == s.ID && f.passes(w, at, n, amount) })
		}
	}
	for i, w := range f.Wires {
		for n, amount := range sampleOrders {
			if f.passes(w, at, n, amount) {
				counts[i]++
			}
		}
	}
	return counts
}

// passes reports whether the order n goes down a wire. at has the orders that
// come to each step.
func (f *flow) passes(w wire, at map[int][]bool, n, amount int) bool {
	s := f.step(w.From)
	return at[w.From][n] && (s.Kind != "if" || (amount > largeOver[s.Choice]) == (w.Out == "yes"))
}
