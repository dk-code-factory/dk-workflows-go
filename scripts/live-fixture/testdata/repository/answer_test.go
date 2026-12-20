package fixture

import (
	"os"
	"testing"
)

func TestFixtureSmoke(t *testing.T) {
	t.Parallel()
	if answer() < 1 {
		t.Fatal("answer must be positive")
	}
}

func TestFixtureRound(t *testing.T) {
	t.Parallel()
	if os.Getenv("DK_FIXTURE_ACTIONS") != "1" {
		t.Skip("remote validation only")
	}
	if flakeFixture(t) {
		t.Skip("development PR only")
	}
	if answer() != 2 || answerLabel() != "two" {
		t.Fatal("the answer must be 2 and its label must be two")
	}
}

func TestFixtureFlake(t *testing.T) {
	t.Parallel()
	if os.Getenv("DK_FIXTURE_ACTIONS") != "1" {
		t.Skip("remote validation only")
	}
	if !flakeFixture(t) {
		t.Skip("controlled flake enabled only on the dedicated fixture PR")
	}
	if os.Getenv("DK_FIXTURE_ACTIONS_ATTEMPT") == "1" {
		t.Fatal("dedicated fixture first-attempt failure")
	}
}

func flakeFixture(t *testing.T) bool {
	t.Helper()
	_, err := os.Stat("flake.enabled")
	if os.IsNotExist(err) {
		return false
	}
	if err != nil {
		t.Fatal(err)
	}
	return true
}
