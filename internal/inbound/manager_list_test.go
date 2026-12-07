package inbound_test

import (
	"github.com/hhy50/vnray/internal/access"
	"reflect"
	"testing"
)

func TestManagerListOrder(t *testing.T) {
	st := testStore(t)
	m := newTestManager(st, access.NewBindings(st), nil, nil)
	want := []string{"sqlite-web", "ss", "v2ray", "vnray-user"}
	for range 20 {
		statuses := m.List()
		got := make([]string, len(statuses))
		for i, status := range statuses {
			got[i] = status.Name
		}
		if !reflect.DeepEqual(got, want) {
			t.Fatalf("plugin order = %v, want %v", got, want)
		}
	}
}
