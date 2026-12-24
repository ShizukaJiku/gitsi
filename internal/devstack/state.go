package devstack

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"github.com/ShizukaJiku/gitsi/internal/fsx"
)

// State records the applied plan and enough progress to retry a failed selection.
type State struct {
	Applied          *Plan                        `json:"applied,omitempty"`
	Fingerprint      string                       `json:"fingerprint,omitempty"`       // of what Applied was deployed from; see resume
	FingerprintParts map[string]string            `json:"fingerprint_parts,omitempty"` // what it was made of, to say what changed
	Pending          *Plan                        `json:"pending,omitempty"`
	Stage            string                       `json:"stage,omitempty"`
	Failure          string                       `json:"failure,omitempty"`
	Component        string                       `json:"component,omitempty"`
	Restoration      string                       `json:"restoration,omitempty"`
	InProgress       bool                         `json:"in_progress,omitempty"`
	Kept             bool                         `json:"kept,omitempty"` // a failed up left its deployment running: see KeptFor
	retry            bool                         // this run continues a kept deployment
	Destinations     map[string]string            `json:"destinations,omitempty"`
	OldGateway       string                       `json:"old_gateway,omitempty"`   // a gateway container on another gitsi; only in the answer to status
	Usage            *StackUsage                  `json:"usage,omitempty"`         // only in the answer to status, like Destinations
	Off              []string                     `json:"off,omitempty"`           // roots stopped by name: up leaves them off until they are named again
	Without          []string                     `json:"without,omitempty"`       // those of Off stopped although something needs them
	KeepsCommits     bool                         `json:"keeps_commits,omitempty"` // set by a hub that deploys a commit its mirror's branch moved on from
	MirrorNotices    map[string]MirrorRef         `json:"mirror_notices,omitempty"`
	Updated          time.Time                    `json:"updated,omitzero"`
	Source           string                       `json:"-"`
	PendingSource    string                       `json:"-"`
	Builds           map[string]string            `json:"-"`
	BuildParts       map[string]map[string]string `json:"build_parts,omitempty"`   // what each recorded build key was made of, to say what changed
	Brought          map[string]bool              `json:"brought,omitempty"`       // builds another hub made: see BringBuilds
	BroughtPlan      *Plan                        `json:"brought_plan,omitempty"`  // what another hub had deployed, until something is here: see BringPlan
	BroughtTried     bool                         `json:"brought_tried,omitempty"` // Pending is an attempt made since
	Jobs             map[string]string            `json:"-"`
	// Orphans are the listeners that a stop could not retire because the gateway was not running: see retireOrphans.
	Orphans      []string `json:"orphans,omitempty"`
	restoredTags map[string]string
	effective    string
	change       *transition
	mirrorSeen   map[string]MirrorRef
	previous     map[string]previousDeployment
	stopped      map[string][]string
}

type diskState struct {
	State
	Source        string                        `json:"source,omitempty"`
	PendingSource string                        `json:"pending_source,omitempty"`
	Builds        map[string]string             `json:"builds,omitempty"`
	Jobs          map[string]string             `json:"jobs,omitempty"`
	RestoredTags  map[string]string             `json:"restored_tags,omitempty"`
	Effective     string                        `json:"effective,omitempty"`
	Change        *transition                   `json:"transition,omitempty"`
	MirrorSeen    map[string]MirrorRef          `json:"mirror_seen,omitempty"`
	Previous      map[string]previousDeployment `json:"previous_deployments,omitempty"`
	Stopped       map[string][]string           `json:"stopped_containers,omitempty"`
}

// Status returns the last applied plan and any interrupted stage.
func (e Engine) Status() (State, error) {
	var disk diskState
	data, err := os.ReadFile(filepath.Join(e.Work, "state.json"))
	if err == nil {
		err = json.Unmarshal(data, &disk)
	}
	if err != nil && !os.IsNotExist(err) {
		return State{}, fmt.Errorf("read project state: %w", err)
	}
	disk.State.Source, disk.State.PendingSource, disk.State.Builds, disk.State.Jobs = disk.Source, disk.PendingSource, disk.Builds, disk.Jobs
	disk.State.effective, disk.State.change = disk.Effective, disk.Change
	disk.State.mirrorSeen = disk.MirrorSeen
	disk.State.restoredTags = disk.RestoredTags
	disk.State.previous = disk.Previous
	disk.State.stopped = disk.Stopped
	disk.State.InProgress = disk.Change != nil
	if disk.State.Builds == nil {
		disk.State.Builds = map[string]string{}
	}
	if disk.State.Jobs == nil {
		disk.State.Jobs = map[string]string{}
	}
	return disk.State, nil
}

func (e Engine) save(s *State) error {
	s.Updated = time.Now().UTC()
	s.InProgress = s.change != nil
	data, err := json.MarshalIndent(diskState{
		State: *s, Source: s.Source, PendingSource: s.PendingSource, Builds: s.Builds,
		Jobs: s.Jobs, Effective: s.effective, Change: s.change, MirrorSeen: s.mirrorSeen,
		Previous: s.previous, Stopped: s.stopped, RestoredTags: s.restoredTags,
	}, "", "  ")
	if err != nil {
		return err
	}
	return fsx.WriteFileAtomic(filepath.Join(e.Work, "state.json"), data, 0o600)
}

func (e Engine) stateStage(s *State, stage string, action func() error) (err error) {
	s.Stage, s.Failure, s.Component = stage, "", ""
	if err := e.save(s); err != nil {
		return err
	}
	if e.Stage != nil {
		defer e.Stage(stage)(&err)
	} else {
		e.report("Devstack stage: " + stage)
		begin := time.Now()
		defer func() { e.report(fmt.Sprintf("Stage %s took %s", stage, time.Since(begin).Round(time.Second))) }()
	}
	if err = action(); err != nil {
		s.Failure = err.Error()
		var component *componentError
		if errors.As(err, &component) {
			s.Component = component.name
		}
		return errors.Join(fmt.Errorf("%s: %w", stage, err), e.save(s))
	}
	return nil
}
