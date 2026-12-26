package events

import "testing"

func TestBus(t *testing.T) {
	b := NewBus[int](2)
	b.Emit(0) // nobody listens
	ch, cancel := b.Subscribe()
	for i := 1; i <= 3; i++ {
		b.Emit(i)
	}
	if a, c := <-ch, <-ch; a != 2 || c != 3 {
		t.Errorf("a slow subscriber keeps the newest values: got %d, %d", a, c)
	}
	cancel()
	cancel()
	if _, ok := <-ch; ok || b.Subscribers() != 0 {
		t.Error("cancel closes the channel")
	}
	other, _ := b.Subscribe()
	b.Close()
	if _, ok := <-other; ok {
		t.Error("Close ends subscriptions")
	}
	late, _ := b.Subscribe()
	if _, ok := <-late; ok {
		t.Error("a closed bus takes no subscribers")
	}
}
