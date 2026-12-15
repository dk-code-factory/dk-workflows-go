package workflow

import (
	"fmt"
	"os"
	"testing"
)

func TestDynamic(t *testing.T) {
	for _, name := range []string{"first", "second"} {
		t.Run(name, func(t *testing.T) {
			if Value() != 1 {
				t.Fatal("value")
			}
		})
	}
}
func TestSkipped(t *testing.T) { t.Skip("explicit fixture skip retained as skip") }
func TestFailureProbe(t *testing.T) {
	if os.Getenv("CI_PARTITION_FORCE_FAIL") == "1" {
		t.Fatal("deliberate command failure")
	}
}
func Example() {
	fmt.Println(Value()) // Output: 1
}
func FuzzRoundTrip(f *testing.F) {
	f.Add("first")
	f.Add("second")
	f.Fuzz(func(t *testing.T, s string) {
		if len(s) < 0 {
			t.Fatal("length")
		}
	})
}
