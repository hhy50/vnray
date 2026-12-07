package eventbus

import "testing"

func TestBusPublishOrder(t *testing.T) {
	var bus Bus[string]
	var got []string
	bus.Subscribe(func(e string) { got = append(got, e+"-1") })
	bus.Subscribe(func(e string) { got = append(got, e+"-2") })
	bus.Publish("a")
	bus.Publish("b")
	want := []string{"a-1", "a-2", "b-1", "b-2"}
	for i, w := range want {
		if got[i] != w {
			t.Fatalf("event %d: got %q want %q", i, got[i], w)
		}
	}
}

func TestBusSubscribeAfterPublish(t *testing.T) {
	var bus Bus[int]
	bus.Publish(1)
	called := false
	bus.Subscribe(func(int) { called = true })
	bus.Publish(2)
	if !called {
		t.Fatal("subscriber registered after first publish did not receive later events")
	}
}

func TestBusPublishWithoutSubscribers(t *testing.T) {
	var bus Bus[int]
	bus.Publish(1)
}
