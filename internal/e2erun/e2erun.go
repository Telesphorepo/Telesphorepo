// Package e2erun holds the rules of an e2e run that "go tool task test" enforces and the e2e
// TestMain checks: the time budget of a zone's tests, scaled to the speed of the computer, the
// cooldown between the runs of a checkout, and the ticket of the run in progress, which only
// "go tool task test" hands out. The scale and macOS zones are not e2e runs: none of this
// applies to them.
package e2erun

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"time"
)

const (
	// ReferenceBudget is the time the entire suite (core, clients, and import together) may take
	// on the reference computer, from the first zone to the last; the server image build and
	// calibration do not count. Every test must finish and pass within it. It keeps the suite
	// small, lean and focused: a change that does not fit makes its tests leaner, it never raises
	// ReferenceBudget.
	ReferenceBudget = 5 * time.Minute

	// ReferenceZoneBudget is the most any single zone may take on the reference computer, so no
	// single zone can consume the whole 5-minute suite budget.
	ReferenceZoneBudget = 3 * time.Minute

	// ReferenceCalibration is the time of the calibration batch of "go tool task test" (a fixed
	// piece of the work of the tests) on the reference computer. A computer whose calibration
	// takes longer gets a longer budget, a faster one a shorter (Budget / ZoneBudget).
	ReferenceCalibration = 1200 * time.Millisecond

	// The budget of a computer stays within these multiples of the reference budget, so a
	// disturbed calibration cannot make it absurd. The floor is higher than the calibration alone
	// suggests for a fast computer: much of a test's time (downloads from registries, JVM starts)
	// does not shrink with a faster CPU.
	minBudgetScale, maxBudgetScale = 0.75, 3.0

	// TicketEnv is the variable that carries the ticket of the run to the test binaries.
	TicketEnv = "E2E_RUN_TICKET"

	// Image is the server image that "go tool task test" builds for the run (E2E_IMAGE names
	// another one and skips the build).
	Image = "telesphorepo-e2e:latest"

	// DataVolumePrefix is the prefix of the data volumes that the harness names with RandName.
	DataVolumePrefix = "telesphorepo-data"

	// RandNameBytes is the number of random bytes of the harness's RandName.
	RandNameBytes = 4
)

func budgetScale(calibration time.Duration) float64 {
	scale := float64(calibration) / float64(ReferenceCalibration)
	return min(max(scale, minBudgetScale), maxBudgetScale)
}

// Budget is the budget of a whole run (all zones together) on a computer whose calibration took
// calibration: ReferenceBudget scaled by calibration / ReferenceCalibration, within 0.75x to 3x.
func Budget(calibration time.Duration) time.Duration {
	return time.Duration(float64(ReferenceBudget) * budgetScale(calibration)).Round(time.Second)
}

// ZoneBudget is the budget of a single zone on a computer whose calibration took calibration:
// ReferenceZoneBudget scaled by calibration / ReferenceCalibration, within 0.75x to 3x.
func ZoneBudget(calibration time.Duration) time.Duration {
	return time.Duration(float64(ReferenceZoneBudget) * budgetScale(calibration)).Round(time.Second)
}

// LeftoverVolume matches the volumes the harness names with RandName and DataVolumePrefix. The
// bare "telesphorepo-data" volume of a person's own server never matches.
var LeftoverVolume = regexp.MustCompile(`^` + regexp.QuoteMeta(DataVolumePrefix) + `-[0-9a-f]{` + strconv.Itoa(2*RandNameBytes) + `}$`)

// Running is the run in progress on this computer: one at a time.
type Running struct {
	PID         int           `json:"pid"`
	Root        string        `json:"root"`
	Ticket      string        `json:"ticket"`
	Started     time.Time     `json:"started"`
	Calibration time.Duration `json:"calibration"`
	Budget      time.Duration `json:"budget"` // of the tests of each zone of the run
}

// Dir is the folder of the state of the runs of this computer.
func Dir() (string, error) {
	d, err := os.UserCacheDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(d, "telesphorepo", "e2e"), nil
}

// RunningFile is the file of the run in progress.
func RunningFile() (string, error) {
	d, err := Dir()
	if err != nil {
		return "", err
	}
	return filepath.Join(d, "running.json"), nil
}

// ReadRunning reads the run in progress; os.ErrNotExist when none runs.
func ReadRunning() (Running, error) {
	var r Running
	f, err := RunningFile()
	if err != nil {
		return r, err
	}
	b, err := os.ReadFile(f)
	if err != nil {
		return r, err
	}
	if err := json.Unmarshal(b, &r); err != nil {
		return r, fmt.Errorf("%s: %w", f, err)
	}
	return r, nil
}

// ErrNoTicket is the refusal of a test binary that "go tool task test" did not start.
var ErrNoTicket = fmt.Errorf("start the e2e tests with \"go tool task test\" (see AGENTS.md): it builds the image once, "+
	"holds the whole suite to a calibrated budget (%s total, %s per zone on the reference machine) and keeps a cooldown between the runs on this computer", ReferenceBudget, ReferenceZoneBudget)

// CheckTicket returns the run in progress when ticket is its ticket.
func CheckTicket(ticket string) (Running, error) {
	if ticket == "" {
		return Running{}, ErrNoTicket
	}
	r, err := ReadRunning()
	if errors.Is(err, os.ErrNotExist) || (err == nil && (r.Ticket != ticket || r.Budget <= 0)) {
		return Running{}, ErrNoTicket
	}
	return r, err
}
