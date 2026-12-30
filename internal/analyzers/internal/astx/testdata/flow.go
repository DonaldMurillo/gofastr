package p

import "os"

type S struct{ inner *S }

func (s *S) close()          {}
func (s *S) twin()           {}
func cleanup()               {}
func twin()                  {}
func three() (int, int, int) { return 1, 2, 3 }
func gen[K any](k K)         {}

func bind() {
	a, b := 1, "two"
	c, err := os.Open("f")
	var d = a
	var e, f = 1, 2
	a += 1
	x, y, z := three()
	_, _, _, _, _, _, _, _, _ = b, c, err, d, e, f, x, y, z
}

func defers(s *S) {
	defer func() { recover() }()
	defer cleanup()
	defer (cleanup)()
	defer s.close()
	defer os.Exit(1)
	defer gen(1)
	gen[int](2)
	twin()
	s.inner.close()
}

func recBare()       { recover() }
func recParen()      { (recover)() }
func recAssign()     { r := recover(); _ = r }
func recVar()        { var r = recover(); _ = r }
func recReturn() any { return recover() }
func recIfInit() {
	if r := recover(); r != nil {
		_ = r
	}
}
func recIfCond() {
	if recover() != nil {
		cleanup()
	}
}
func recSwitchTag() {
	switch recover() {
	}
}
func recSwitchInit() {
	switch r := recover(); r {
	}
}
func recTypeSwitch() {
	switch recover().(type) {
	}
}
func recFirstOperand(o bool)  { _ = recover() != nil && o }
func notSecondOperand(o bool) { _ = o && recover() != nil }
func notRepanic() {
	if r := recover(); r != nil {
		panic(r)
	}
}
func notEmpty()  {}
func notLater()  { cleanup(); recover() }
func notNested() { func() { recover() }() }
func notLoop() {
	for {
		recover()
	}
}
func notShadowed(recover func() any) { recover() }
