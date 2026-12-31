//go:build race

package workflow

import "time"

const feedbackObservationLimit = 230 * time.Second

const raceProfile = true
