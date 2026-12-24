// Package state holds shotqueue's runtime model: cameras, presets, groups and queueing.
// Ported from the old server's state.js + logic.js. Nothing here is persisted directly; main
// wires OnMutate to save a "latest" config (see internal/config) after every change, and
// reloads it via LoadConfig on startup.
package state

import (
	"errors"
	"fmt"
	"math/rand"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"

	"shotqueue-backend/internal/atem"
	"shotqueue-backend/internal/ptz"
)

const idChars = "0123456789abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ"

// genID returns a random 9-character alphanumeric ID. Collisions are astronomically unlikely
// (62^9 possibilities) and are not checked for.
func genID() string {
	b := make([]byte, 9)
	for i := range b {
		b[i] = idChars[rand.Intn(len(idChars))]
	}
	return string(b)
}

// idlePollInterval is how often Start's poll loop re-reads every camera's live position, to catch
// moves made by anything other than TriggerPreset (an external controller, a physical joystick,
// etc). Only runs while at least one websocket client is connected.
const idlePollInterval = 1 * time.Second

// focusModePollInterval is how often the poll loop re-checks each camera's focus mode (Manual vs
// Auto), to flag cameras that have drifted into continuous auto focus.
const focusModePollInterval = 4 * time.Second

type LogicError struct {
	Message string
	Status  int
}

func (e *LogicError) Error() string { return e.Message }

func newErr(status int, format string, args ...any) *LogicError {
	return &LogicError{Message: fmt.Sprintf(format, args...), Status: status}
}

type Group struct {
	ID      int      `json:"id"`
	Name    string   `json:"name"`
	Members []string `json:"members"`
	Color   string   `json:"color"` // "#rrggbb"
}

// MaxGroups is the most groups a camera can have (see AddGroup).
const MaxGroups = 8

// DefaultGroupCount is how many groups a newly added camera starts with.
const DefaultGroupCount = 1

// GroupColors is the swatch palette. The first 4 are the legacy per-slot colors, which groups
// without a stored color get by index. Keep in sync with frontend/src/colors.js.
var GroupColors = []string{"#389660", "#3a77c4", "#e88a24", "#e0c029", "#9a68cc", "#35b0b0", "#8a5a3c", "#d055a0"}

var colorRe = regexp.MustCompile(`^#[0-9a-fA-F]{6}$`)

func validColor(c string) bool { return colorRe.MatchString(c) }

// nextGroupColor returns the first palette color unused by groups, else the least-used one.
func nextGroupColor(groups []*Group) string {
	counts := make(map[string]int, len(GroupColors))
	for _, g := range groups {
		counts[strings.ToLower(g.Color)]++
	}
	best := GroupColors[0]
	for _, c := range GroupColors {
		if counts[c] < counts[best] {
			best = c
		}
	}
	return best
}

// nextGroupName returns the lowest unused "Group N".
func nextGroupName(groups []*Group) string {
	used := make(map[string]bool, len(groups))
	for _, g := range groups {
		used[g.Name] = true
	}
	for n := 1; ; n++ {
		if name := fmt.Sprintf("Group %d", n); !used[name] {
			return name
		}
	}
}

// newGroupLocked appends a default-named, auto-colored group to cam; caller must hold s.mu.
func newGroupLocked(cam *Camera) *Group {
	g := &Group{ID: cam.nextGroupID, Name: nextGroupName(cam.Groups), Color: nextGroupColor(cam.Groups), Members: []string{}}
	cam.nextGroupID++
	cam.Groups = append(cam.Groups, g)
	return g
}

// DefaultColumnCount is the thumbnail-grid column count a newly added camera starts with.
const DefaultColumnCount = 2

type Preset struct {
	ID               string
	Name             string
	Target           ptz.Position
	Thumbnail        []byte
	ThumbnailVersion int
	WasTaken         bool
	Focus            *int            // nil = none stored; a manual-focus camera one-touch focuses after arriving, then stores the result
	FocusPoint       *ptz.FocusPoint // nil = generic focus mode; otherwise auto-focus targets this point. Never mutated in place
}

type Queued struct {
	PresetID string `json:"presetId"`
	Origin   string `json:"origin"` // "manual" | "auto"
}

type Camera struct {
	CameraNum          int
	Client             ptz.Camera
	Status             string // "live" | "preview" | "none"
	TriggeringPresetID *string
	TriggerGen         int
	CurrentPosition    *ptz.Position
	ActivePresetID     *string
	LastTriggeredID    string // tie-breaker when several presets match the current position
	LastActivePresetID string // most recently active or triggered preset (runtime only)
	Presets            []*Preset
	Groups             []*Group
	ColumnCount        int
	IsSequence         bool // auto-queue mode: next preset in the group (true) or random (false)
	IsHidden           bool // hidden cameras keep their presets/groups but sit out polling, tally and thumbnail generation
	SelectedGroupID    *int
	SelectedGroupIDs   []int          // multi-group auto-queue: selected groups in list order (SelectedGroupID is nil then)
	SelectedMode       string         // "" (single/none) | "alternate" | "union"
	LastMultipleMode   string         // mode a modifier key selects in the UI; runtime only, derived from scenes on config load
	altLast            map[int]string // alternate mode: last auto-queued preset per group (runtime only)
	altLastGroup       int            // alternate mode: group of the last auto-queued preset, 0 = none yet
	Queued             *Queued
	nextGroupID        int
	Generating         bool
	PollError          string // "" or "401", set when polling the camera fails
	AutoFocus          bool   // camera reported continuous auto focus mode on the last check
	lastModeCheck      time.Time
	lastModalFocus     time.Time // when FocusNow last ran, so a save can wait for the lens to settle
}

type Store struct {
	mu            sync.Mutex
	cameras       []*Camera
	scenes        []*Scene
	presetsByID   map[string]*Preset
	broadcast     func()
	onMutate      func()
	genMu         sync.Mutex
	genToken      int
	pollMu        sync.Mutex
	pollStop      chan struct{}
	atemConnected bool
	lastTally     atem.TallyState
}

func New() *Store {
	return &Store{
		presetsByID: make(map[string]*Preset),
		broadcast:   func() {},
		onMutate:    func() {},
	}
}

func (s *Store) SetBroadcaster(fn func()) { s.broadcast = fn }

// SetAtemConnected records whether the ATEM listener currently has a live connection and
// broadcasts the change to connected clients.
func (s *Store) SetAtemConnected(v bool) {
	s.withLock(func() { s.atemConnected = v })
	s.broadcast()
}

// LiveSources returns the ATEM program sources (sorted), including ones that aren't ShotQueue
// cameras. Empty when the ATEM is disconnected.
func (s *Store) LiveSources() []uint16 {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.atemConnected {
		return []uint16{}
	}
	return append([]uint16{}, s.lastTally.Live...)
}

func (s *Store) AtemConnected() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.atemConnected
}

// Start begins polling every camera's live position on idlePollInterval, to detect moves made
// outside of TriggerPreset. The caller (api.Server) invokes this when the first websocket client
// connects, and Stop when the last one disconnects, so idle cameras aren't polled for nothing.
func (s *Store) Start() {
	s.pollMu.Lock()
	defer s.pollMu.Unlock()
	if s.pollStop != nil {
		return
	}
	stop := make(chan struct{})
	s.pollStop = stop
	go s.pollLoop(stop)
}

func (s *Store) Stop() {
	s.pollMu.Lock()
	defer s.pollMu.Unlock()
	if s.pollStop == nil {
		return
	}
	close(s.pollStop)
	s.pollStop = nil
}

func (s *Store) pollLoop(stop chan struct{}) {
	s.pollTick()
	ticker := time.NewTicker(idlePollInterval)
	defer ticker.Stop()
	for {
		select {
		case <-stop:
			return
		case <-ticker.C:
			s.pollTick()
		}
	}
}

// pollTick re-reads every camera's live position and broadcasts once if any camera's
// activePresetId actually changed as a result. When a camera lands on a preset this way (e.g.
// moved by an external controller rather than TriggerPreset), it also refreshes that preset's
// thumbnail, so the thumbnail stays in sync regardless of what caused the move.
func (s *Store) pollTick() {
	changed := false
	for _, cam := range s.Cameras() {
		if s.IsHidden(cam) {
			continue
		}
		before := s.ActivePresetID(cam)
		beforeErr := s.PollError(cam)
		s.RefreshPosition(cam.CameraNum)
		after := s.ActivePresetID(cam)
		if !strPtrEqual(before, after) {
			changed = true
			if after != nil {
				go s.refreshPresetThumbnail(cam.CameraNum, *after)
			}
		}
		if s.PollError(cam) != beforeErr {
			changed = true
		}
		if s.refreshFocusModeIfDue(cam.CameraNum) {
			changed = true
		}
	}
	if changed {
		s.broadcast()
	}
}

func strPtrEqual(a, b *string) bool {
	if a == nil || b == nil {
		return a == b
	}
	return *a == *b
}

// SetOnMutate registers a hook called after every mutation that changes cameras, presets or
// groups (but not runtime-only state like trigger/queue/tally). Used by main to persist a
// "latest" config after each change.
func (s *Store) SetOnMutate(fn func()) { s.onMutate = fn }

func (s *Store) withLock(fn func()) {
	s.mu.Lock()
	defer s.mu.Unlock()
	fn()
}

func (s *Store) findCameraLocked(cameraNum int) *Camera {
	for _, c := range s.cameras {
		if c.CameraNum == cameraNum {
			return c
		}
	}
	return nil
}

// FindCamera returns a camera by cameraNum, or nil.
func (s *Store) FindCamera(cameraNum int) *Camera {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.findCameraLocked(cameraNum)
}

// Cameras returns a snapshot of the camera list.
func (s *Store) Cameras() []*Camera {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]*Camera, len(s.cameras))
	copy(out, s.cameras)
	return out
}

// CameraSeed is a camera's connection info, used to create or refresh a Camera's ptz.Client.
type CameraSeed struct {
	CameraNum int
	Type      string
	Host      string
	Port      string
	Username  string
	Password  string
}

// UpsertCamera ensures a Camera exists for seed.CameraNum: creating one (with default groups) if
// it's new, or just rebuilding its ptz.Client in place if it already exists (connection info was
// edited while the camera is active) — presets/groups/columnCount are left untouched either way.
func (s *Store) UpsertCamera(seed CameraSeed) *Camera {
	var cam *Camera
	var isNew bool
	s.withLock(func() {
		cam = s.findCameraLocked(seed.CameraNum)
		if cam == nil {
			isNew = true
			cam = &Camera{
				CameraNum:   seed.CameraNum,
				Client:      ptz.NewCamera(seed.Type, seed.Host, seed.Port, seed.Username, seed.Password),
				Status:      "none",
				ColumnCount: DefaultColumnCount,
				IsSequence:  true,
				nextGroupID: 1,
			}
			for i := 0; i < DefaultGroupCount; i++ {
				newGroupLocked(cam)
			}
			s.cameras = append(s.cameras, cam)
			sortCameras(s.cameras)
			s.ensureSceneEntriesLocked()
		} else {
			cam.Client = ptz.NewCamera(seed.Type, seed.Host, seed.Port, seed.Username, seed.Password)
		}
	})
	if isNew {
		s.reconcileCameraTally(cam)
	}
	s.broadcast()
	s.onMutate()
	return cam
}

// SetColumnCount updates a camera's thumbnail-grid column count.
func (s *Store) SetColumnCount(cameraNum int, columnCount int) error {
	var found bool
	s.withLock(func() {
		cam := s.findCameraLocked(cameraNum)
		if cam == nil {
			return
		}
		found = true
		cam.ColumnCount = columnCount
	})
	if !found {
		return ErrNotFound
	}
	s.broadcast()
	s.onMutate()
	return nil
}

// SetHidden shows or hides a camera without touching its presets or groups. Hiding also clears
// its runtime state (tally status, queue, poll error) since nothing keeps that current while
// hidden; unhiding re-syncs tally against the last known ATEM snapshot.
func (s *Store) SetHidden(cameraNum int, hidden bool) error {
	var cam *Camera
	s.withLock(func() {
		cam = s.findCameraLocked(cameraNum)
		if cam == nil {
			return
		}
		cam.IsHidden = hidden
		if hidden {
			cam.Status = "none"
			cam.Queued = nil
			cam.PollError = ""
		}
	})
	if cam == nil {
		return ErrNotFound
	}
	if !hidden {
		s.reconcileCameraTally(cam)
	}
	s.broadcast()
	s.onMutate()
	return nil
}

func (s *Store) IsHidden(cam *Camera) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return cam.IsHidden
}

func sortCameras(cams []*Camera) {
	sort.Slice(cams, func(i, j int) bool { return cams[i].CameraNum < cams[j].CameraNum })
}

func (s *Store) RemoveCamera(cameraNum int) error {
	var found bool
	s.withLock(func() {
		for i, c := range s.cameras {
			if c.CameraNum == cameraNum {
				found = true
				for _, p := range c.Presets {
					delete(s.presetsByID, p.ID)
				}
				s.cameras = append(s.cameras[:i], s.cameras[i+1:]...)
				s.ensureSceneEntriesLocked()
				return
			}
		}
	})
	if !found {
		return ErrNotFound
	}
	s.broadcast()
	s.onMutate()
	return nil
}

// ActivePresetID reports which preset (if any) the camera's last-known position matches.
func (s *Store) ActivePresetID(cam *Camera) *string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return activePresetIDLocked(cam)
}

func (s *Store) PollError(cam *Camera) string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return cam.PollError
}

func abs(a int) int {
	if a < 0 {
		return -a
	}
	return a
}

// activePresetIDLocked reports which preset (if any) the camera is actually sitting on, per the
// cached value last written by recomputeActivePresetLocked.
func activePresetIDLocked(cam *Camera) *string {
	return cam.ActivePresetID
}

// recomputeActivePresetLocked refreshes cam.ActivePresetID from cam.CurrentPosition. Called
// whenever a fresh position reading comes in (RefreshPosition, finishTrigger) - never while a
// trigger is in flight, since triggerPreset clears ActivePresetID immediately and owns the
// position until the move settles.
func recomputeActivePresetLocked(cam *Camera) {
	cam.ActivePresetID = nil
	if cam.CurrentPosition == nil {
		return
	}
	for _, p := range cam.Presets {
		if !cam.Client.CloseEnough(*cam.CurrentPosition, p.Target) {
			continue
		}
		// With duplicate presets, prefer the most recently triggered one; else the first match.
		if cam.ActivePresetID == nil || p.ID == cam.LastTriggeredID {
			id := p.ID
			cam.ActivePresetID = &id
			cam.LastActivePresetID = id
		}
		if p.ID == cam.LastTriggeredID {
			return
		}
	}
}

// ClientFor returns the PTZ client for a camera, safe to use concurrently with camera edits.
func (s *Store) ClientFor(cameraNum int) (ptz.Camera, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	cam := s.findCameraLocked(cameraNum)
	if cam == nil {
		return nil, false
	}
	return cam.Client, true
}

func (s *Store) PresetThumbnail(presetID string) ([]byte, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	p, ok := s.presetsByID[presetID]
	if !ok {
		return nil, false
	}
	return p.Thumbnail, true
}

// MatchThumbnail returns the thumbnail of the current preset on cameraNum nearest to target
// (within the camera's CloseEnough), if any.
func (s *Store) MatchThumbnail(cameraNum int, target ptz.Position) []byte {
	s.mu.Lock()
	defer s.mu.Unlock()
	cam := s.findCameraLocked(cameraNum)
	if cam == nil {
		return nil
	}
	return nearestThumbnail(cam.Client, cam.Presets, target)
}

var ErrNotFound = errors.New("not found")
