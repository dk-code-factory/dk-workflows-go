//go:build !race

package workflow

import "time"

const feedbackObservationLimit = 120 * time.Second

const raceProfile = false
