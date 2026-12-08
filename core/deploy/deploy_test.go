package deploy

import "testing"

func TestShapeFacts(t *testing.T) {
	cases := []struct {
		s                  Shape
		declared, repl, sp bool
		words              string
	}{
		{Shape{}, false, false, false, "undeclared"},
		{Shape{Replicas: 1, Disk: Ephemeral}, true, false, false, "1 replica, ephemeral disk"},
		{Shape{Replicas: 3, Disk: Persistent}, true, true, true, "3 replicas, persistent disk"},
		{Shape{Replicas: 3, Disk: Shared}, true, true, false, "3 replicas, shared disk"},
		{Shape{Replicas: 2}, true, true, true, "2 replicas"},
		{Shape{ScaleToZero: true}, true, false, false, "scales to zero"},
	}
	for _, tc := range cases {
		if got := tc.s.Declared(); got != tc.declared {
			t.Errorf("%+v Declared = %v", tc.s, got)
		}
		if got := tc.s.Replicated(); got != tc.repl {
			t.Errorf("%+v Replicated = %v", tc.s, got)
		}
		if got := tc.s.SplitsFiles(); got != tc.sp {
			t.Errorf("%+v SplitsFiles = %v", tc.s, got)
		}
		if got := tc.s.String(); got != tc.words {
			t.Errorf("%+v String = %q, want %q", tc.s, got, tc.words)
		}
	}
}

type ptrChecker struct{ id int }

func (*ptrChecker) CheckDeployShape(Shape) []Finding { return []Finding{{Problem: "p"}} }

type sliceHolder struct{ v []int }

func (sliceHolder) CheckDeployShape(Shape) []Finding { return nil }

func TestAsk(t *testing.T) {
	if got := Ask(&ptrChecker{}, Shape{}); len(got) != 1 {
		t.Fatalf("a checker: %+v", got)
	}
	var nilPtr *ptrChecker
	if got := Ask(nilPtr, Shape{}); got != nil {
		t.Fatalf("a nil pointer checker was asked: %+v", got)
	}
	if got := Ask(42, Shape{}); got != nil {
		t.Fatalf("a value that is no checker: %+v", got)
	}
	if got := Ask(nil, Shape{}); got != nil {
		t.Fatalf("nil: %+v", got)
	}
}

func TestSame(t *testing.T) {
	p := &ptrChecker{id: 1}
	if !Same(p, p) || Same(p, &ptrChecker{id: 1}) {
		t.Fatal("pointer identity")
	}
	if Same(sliceHolder{v: []int{1}}, sliceHolder{v: []int{1}}) {
		t.Fatal("values whose == panics count as different")
	}
	if Same(nil, p) || !Same(nil, nil) {
		t.Fatal("nil")
	}
}
