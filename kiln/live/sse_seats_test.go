package live

import "testing"

func TestSSESeatsRefuseAtTheSharedCap(t *testing.T) {
	var r sseSeatRegistry
	var held []*sseSeat
	for i := range 16 {
		seat, ok := r.admit("10.0.0.1")
		if !ok {
			t.Fatalf("stream %d refused below the cap of 16", i+1)
		}
		held = append(held, seat)
	}
	if _, ok := r.admit("10.0.0.1"); ok {
		t.Fatal("the 17th stream from one peer was seated")
	}
	if _, ok := r.admit("10.0.0.2"); !ok {
		t.Fatal("another peer was refused for the first peer's seats")
	}
	r.release(held[0])
	r.release(held[0])
	if _, ok := r.admit("10.0.0.1"); !ok {
		t.Fatal("a released seat was not freed")
	}
	if _, ok := r.admit("10.0.0.1"); ok {
		t.Fatal("releasing one seat twice freed two")
	}
}
