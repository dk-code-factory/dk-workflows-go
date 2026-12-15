package fixture

import "testing"

func TestRoot(t *testing.T) {
	if Value() != 1 {
		t.Fatal("value")
	}
}
