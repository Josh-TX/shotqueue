package state

import (
	"log"
	"math/rand"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"shotqueue-backend/internal/atem"
	"shotqueue-backend/internal/ptz"
	"shotqueue-backend/internal/ptz/auth"
)

const triggerPollInterval = 150 * time.Millisecond
const triggerTimeout = 5 * time.Second

// RefreshPosition live-queries the camera's actual position and updates the cached value used for
// activePresetId, so the idle poll loop (Store.Start) notices moves made by anything other than
// TriggerPreset (an external controller, a physical joystick, etc). A no-op while a trigger is in
// flight, since that goroutine owns the position until it settles.
func (s *Store) RefreshPosition(cameraNum int) {
	s.mu.Lock()
	cam := s.findCameraLocked(cameraNum)
	if cam == nil || cam.TriggeringPresetID != nil {
		s.mu.Unlock()
		return
	}
	client := cam.Client
	s.mu.Unlock()

	pos, err := client.GetPosition()

	s.mu.Lock()
	defer s.mu.Unlock()
	cam = s.findCameraLocked(cameraNum)
	if cam == nil || cam.TriggeringPresetID != nil {
		return
	}
	if err != nil {
		if se, ok := err.(*auth.StatusError); ok {
			cam.PollError = "error " + strconv.Itoa(se.StatusCode)
		} else {
			cam.PollError = "offline"
		}
		return
	}
	cam.PollError = ""
	cam.CurrentPosition = &pos
	recomputeActivePresetLocked(cam)
}

// refreshPresetThumbnail captures a fresh snapshot for presetID, called by pollTick right after it
// notices the camera's position now matches that preset.
func (s *Store) refreshPresetThumbnail(cameraNum int, presetID string) {
	s.mu.Lock()
	cam := s.findCameraLocked(cameraNum)
	if cam == nil {
		s.mu.Unlock()
		return
	}
	client := cam.Client
	s.mu.Unlock()

	thumb, err := client.Snapshot()
	if err != nil {
		return
	}

	s.mu.Lock()
	if preset := s.presetsByID[presetID]; preset != nil {
		preset.Thumbnail = thumb
		preset.ThumbnailVersion++
	}
	s.mu.Unlock()
	s.broadcast()
}

// AddPreset captures the camera's current live position and a snapshot as a new preset.
// focus carries the user's focus choices from the modal. The
// returned warning is non-empty when the preset saved but the focus couldn't be read.
func (s *Store) AddPreset(cameraNum int, name string, groupIDs []int, opts FocusOptions) (*Preset, string, error) {
	s.mu.Lock()
	cam := s.findCameraLocked(cameraNum)
	if cam == nil {
		s.mu.Unlock()
		return nil, "", newErr(404, "camera not found")
	}
	if cam.TriggeringPresetID != nil {
		s.mu.Unlock()
		return nil, "", newErr(409, "camera is currently moving, no thumbnail to capture")
	}
	client := cam.Client
	auto := cam.AutoFocus
	focusedAt := cam.lastModalFocus
	s.mu.Unlock()

	pos, err := client.GetPosition()
	if err != nil {
		return nil, "", newErr(502, "could not read camera position: %v", err)
	}
	focus, warning := captureFocus(cameraNum, client, auto, pos, opts.FocusedAt, focusedAt)
	thumb, err := client.Snapshot()
	if err != nil {
		return nil, "", newErr(502, "could not capture snapshot: %v", err)
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	cam = s.findCameraLocked(cameraNum)
	if cam == nil {
		return nil, "", newErr(404, "camera not found")
	}

	preset := &Preset{
		ID:               genID(),
		Name:             name,
		Target:           pos,
		Focus:            focus,
		FocusPoint:       opts.Point,
		Thumbnail:        thumb,
		ThumbnailVersion: 1,
	}
	cam.Presets = append(cam.Presets, preset)
	cam.CurrentPosition = &pos
	s.presetsByID[preset.ID] = preset

	for _, gid := range groupIDs {
		for _, g := range cam.Groups {
			if g.ID == gid {
				g.Members = append(g.Members, preset.ID)
			}
		}
	}

	go s.broadcast()
	go s.onMutate()
	return preset, warning, nil
}

// FocusOptions are the focus choices made in the add/update preset modal.
type FocusOptions struct {
	Point     *ptz.FocusPoint // nil = generic focus mode
	FocusedAt *ptz.Position   // camera position at the modal's last successful focus, nil = none
}

// captureFocus reads the camera's focus for a new or re-positioned preset. In auto-focus mode the
// value is always kept; in manual mode only if the modal focused (at focusedAt) and the camera
// hasn't moved since. A nil result means "store nothing".
func captureFocus(cameraNum int, client ptz.Camera, auto bool, pos ptz.Position, focusedAt *ptz.Position, focusTime time.Time) (*int, string) {
	if !client.SupportsFocus() || (!auto && (focusedAt == nil || !client.CloseEnough(pos, *focusedAt))) {
		return nil, ""
	}
	if !auto {
		time.Sleep(time.Until(focusTime.Add(focusSaveDelay))) // let the lens settle
	}
	f, err := client.GetFocus()
	if err != nil {
		log.Printf("[state] camera %d: could not read focus: %v", cameraNum, err)
		return nil, "Saved, but the camera's focus could not be read"
	}
	return &f, ""
}

// UpdatePresetPosition re-captures the camera's current live position and a snapshot into an
// existing preset, replacing its saved target and thumbnail.
func (s *Store) UpdatePresetPosition(cameraNum int, presetID string, opts FocusOptions) (string, error) {
	s.mu.Lock()
	cam := s.findCameraLocked(cameraNum)
	if cam == nil {
		s.mu.Unlock()
		return "", newErr(404, "camera not found")
	}
	if cam.TriggeringPresetID != nil {
		s.mu.Unlock()
		return "", newErr(409, "camera is currently moving, no thumbnail to capture")
	}
	client := cam.Client
	auto := cam.AutoFocus
	focusedAt := cam.lastModalFocus
	s.mu.Unlock()

	pos, err := client.GetPosition()
	if err != nil {
		return "", newErr(502, "could not read camera position: %v", err)
	}
	focus, warning := captureFocus(cameraNum, client, auto, pos, opts.FocusedAt, focusedAt)
	thumb, err := client.Snapshot()
	if err != nil {
		return "", newErr(502, "could not capture snapshot: %v", err)
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	cam = s.findCameraLocked(cameraNum)
	if cam == nil {
		return "", newErr(404, "camera not found")
	}
	preset := s.presetsByID[presetID]
	if preset == nil {
		return "", newErr(404, "preset not found")
	}
	preset.Target = pos
	// Not focused in manual mode (or a failed read) clears the old value; the next trigger re-learns it.
	preset.Focus = focus
	preset.FocusPoint = opts.Point
	preset.Thumbnail = thumb
	preset.ThumbnailVersion++
	cam.CurrentPosition = &pos
	recomputeActivePresetLocked(cam)

	go s.broadcast()
	go s.onMutate()
	return warning, nil
}

func (s *Store) RenamePreset(cameraNum int, presetID string, name string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	cam := s.findCameraLocked(cameraNum)
	if cam == nil {
		return newErr(404, "camera not found")
	}
	for _, p := range cam.Presets {
		if p.ID == presetID {
			p.Name = name
			go s.broadcast()
			go s.onMutate()
			return nil
		}
	}
	return newErr(404, "preset not found")
}

// ReorderPresets rearranges cam.Presets to match order, which must contain exactly the IDs of the
// camera's existing presets (in any order).
func (s *Store) ReorderPresets(cameraNum int, order []string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	cam := s.findCameraLocked(cameraNum)
	if cam == nil {
		return newErr(404, "camera not found")
	}
	if len(order) != len(cam.Presets) {
		return newErr(400, "order must include every preset exactly once")
	}
	byID := make(map[string]*Preset, len(cam.Presets))
	for _, p := range cam.Presets {
		byID[p.ID] = p
	}
	reordered := make([]*Preset, len(order))
	for i, id := range order {
		p, ok := byID[id]
		if !ok {
			return newErr(400, "order must include every preset exactly once")
		}
		reordered[i] = p
		delete(byID, id)
	}
	cam.Presets = reordered
	go s.broadcast()
	go s.onMutate()
	return nil
}

func (s *Store) DeletePreset(cameraNum int, presetID string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	cam := s.findCameraLocked(cameraNum)
	if cam == nil {
		return newErr(404, "camera not found")
	}
	found := false
	out := cam.Presets[:0]
	for _, p := range cam.Presets {
		if p.ID == presetID {
			found = true
			delete(s.presetsByID, p.ID)
			continue
		}
		out = append(out, p)
	}
	if !found {
		return newErr(404, "preset not found")
	}
	cam.Presets = out
	for _, g := range cam.Groups {
		members := g.Members[:0]
		for _, id := range g.Members {
			if id != presetID {
				members = append(members, id)
			}
		}
		g.Members = members
	}
	if cam.Queued != nil && cam.Queued.PresetID == presetID {
		cam.Queued = nil
	}
	s.scrubScenePresetLocked(cameraNum, presetID)
	if cam.ActivePresetID != nil && *cam.ActivePresetID == presetID {
		cam.ActivePresetID = nil
	}
	go s.broadcast()
	go s.onMutate()
	return nil
}

func (s *Store) isTriggerableLocked(cam *Camera, preset *Preset, allowLive bool) error {
	if cam.Status == "live" && !allowLive {
		return newErr(409, "cannot trigger a preset while the camera is live")
	}
	if id := activePresetIDLocked(cam); id != nil && *id == preset.ID {
		return newErr(409, "preset is already active")
	}
	if cam.TriggeringPresetID != nil && *cam.TriggeringPresetID == preset.ID {
		return newErr(409, "preset is already triggering")
	}
	return nil
}

func (s *Store) findPresetLocked(cam *Camera, presetID string) *Preset {
	for _, p := range cam.Presets {
		if p.ID == presetID {
			return p
		}
	}
	return nil
}

func (s *Store) TriggerPreset(cameraNum int, presetID string) error {
	_, err := s.triggerPreset(cameraNum, presetID, false)
	return err
}

// triggerPreset is TriggerPreset with an allowLive escape hatch, used only by genCamera when the
// "allow moving a live camera" option is enabled. It returns the TriggerGen it assigned, so a
// caller like genCamera can later tell whether a different trigger (e.g. a manual one) took over
// the camera before this one settled.
func (s *Store) triggerPreset(cameraNum int, presetID string, allowLive bool) (int, error) {
	s.mu.Lock()
	cam := s.findCameraLocked(cameraNum)
	if cam == nil {
		s.mu.Unlock()
		return 0, newErr(404, "camera not found")
	}
	preset := s.findPresetLocked(cam, presetID)
	if preset == nil {
		s.mu.Unlock()
		return 0, newErr(404, "preset not found")
	}
	if err := s.isTriggerableLocked(cam, preset, allowLive); err != nil {
		s.mu.Unlock()
		return 0, err
	}
	wasQueued := cam.Queued != nil && cam.Queued.PresetID == preset.ID
	if wasQueued {
		cam.Queued = nil
	}
	pid := preset.ID
	cam.TriggeringPresetID = &pid
	cam.LastTriggeredID = pid
	cam.LastActivePresetID = pid
	cam.ActivePresetID = nil
	if wasQueued {
		s.autoQueueFillLocked(cam)
	}
	cam.TriggerGen++
	gen := cam.TriggerGen
	client := cam.Client
	target := preset.Target
	auto := cam.AutoFocus
	var focus *int
	if preset.Focus != nil {
		f := *preset.Focus
		focus = &f
	}
	point := preset.FocusPoint
	s.mu.Unlock()

	s.broadcast()
	go s.finishTrigger(cameraNum, presetID, client, target, focus, point, auto, gen)
	return gen, nil
}

// finishTrigger drives one preset move to completion. gen is the camera's TriggerGen at the moment
// this trigger was issued; if a newer trigger has since bumped it, this goroutine's results are
// stale (superseded by whatever the newer trigger is doing) and are discarded instead of being
// written back, so an in-flight trigger can never clobber a later one's preset/thumbnail/position.
func (s *Store) finishTrigger(cameraNum int, presetID string, client ptz.Camera, target ptz.Position, focus *int, point *ptz.FocusPoint, auto bool, gen int) {
	// Manual mode with a stored focus: set it up front so the lens is already in focus when the move
	// lands. In auto mode the camera would ignore it.
	if focus != nil && !auto && client.SupportsFocus() {
		if err := client.SetFocus(*focus); err != nil {
			log.Printf("[state] camera %d: set focus failed: %v", cameraNum, err)
		}
	}
	if err := client.SetPositionRaw(target); err != nil {
		log.Printf("[state] camera %d: set position failed: %v", cameraNum, err)
	}

	deadline := time.Now().Add(triggerTimeout)
	var final ptz.Position = target
	for time.Now().Before(deadline) {
		pos, err := client.GetPosition()
		if err == nil {
			final = pos
			if client.CloseEnough(pos, target) {
				break
			}
		}
		time.Sleep(triggerPollInterval)
	}

	// Manual mode, no stored focus: auto-focus (at the preset's point, if it has one) on whatever it's now framing, unless another
	// trigger has taken over the camera in the meantime. The result is saved after a short delay.
	learnFocus := client.SupportsFocus() && (auto || focus == nil)
	if !auto && focus == nil {
		s.mu.Lock()
		cam := s.findCameraLocked(cameraNum)
		superseded := cam == nil || cam.TriggerGen != gen
		s.mu.Unlock()
		if superseded {
			return
		}
		if client.SupportsFocus() {
			if err := autoFocusOnce(client, point); err != nil {
				log.Printf("[state] camera %d: one-touch focus failed: %v", cameraNum, err)
				learnFocus = false
			}
		}
	}

	thumb, thumbErr := client.Snapshot()

	s.mu.Lock()
	cam := s.findCameraLocked(cameraNum)
	if cam == nil || cam.TriggerGen != gen {
		// A newer trigger superseded this one; let it own the camera's state instead.
		s.mu.Unlock()
		return
	}
	cam.TriggeringPresetID = nil
	cam.CurrentPosition = &final
	recomputeActivePresetLocked(cam)
	if preset := s.presetsByID[presetID]; preset != nil && thumbErr == nil {
		preset.Thumbnail = thumb
		preset.ThumbnailVersion++
	}
	s.mu.Unlock()

	s.broadcast()
	if learnFocus {
		s.saveFocusLater(cameraNum, presetID, client, gen)
	}
}

// focusSaveDelay is how long after a trigger or one-touch focus the camera's focus is read and
// stored on the preset, giving the lens time to settle.
const focusSaveDelay = 2 * time.Second

// saveFocusLater, after focusSaveDelay, stores the camera's current focus on the preset, unless
// something newer (another trigger, a move off the preset, a delete) happened in the meantime.
func (s *Store) saveFocusLater(cameraNum int, presetID string, client ptz.Camera, gen int) {
	time.Sleep(focusSaveDelay)
	s.mu.Lock()
	cam := s.findCameraLocked(cameraNum)
	if cam == nil || cam.TriggerGen != gen || cam.TriggeringPresetID != nil ||
		cam.ActivePresetID == nil || *cam.ActivePresetID != presetID {
		s.mu.Unlock()
		return
	}
	s.mu.Unlock()

	f, err := client.GetFocus()
	if err != nil {
		log.Printf("[state] camera %d: could not read focus: %v", cameraNum, err)
		return
	}

	s.mu.Lock()
	cam = s.findCameraLocked(cameraNum)
	preset := s.presetsByID[presetID]
	if cam == nil || preset == nil || cam.TriggerGen != gen || cam.TriggeringPresetID != nil ||
		cam.ActivePresetID == nil || *cam.ActivePresetID != presetID ||
		(preset.Focus != nil && *preset.Focus == f) {
		s.mu.Unlock()
		return
	}
	preset.Focus = &f
	s.mu.Unlock()

	s.broadcast()
	s.onMutate()
}

// autoFocusOnce runs a single auto-focus pass, at point if there is one.
func autoFocusOnce(client ptz.Camera, point *ptz.FocusPoint) error {
	if point != nil {
		return client.TouchFocus(*point)
	}
	return client.OneTouchFocus()
}

// FocusNow auto-focuses the camera wherever it currently is (at point, if given), for the
// add/update preset modal. It returns the camera's position at the time, which the modal hands
// back when saving.
func (s *Store) FocusNow(cameraNum int, point *ptz.FocusPoint) (ptz.Position, error) {
	var none ptz.Position
	s.mu.Lock()
	cam := s.findCameraLocked(cameraNum)
	if cam == nil {
		s.mu.Unlock()
		return none, newErr(404, "camera not found")
	}
	if cam.TriggeringPresetID != nil {
		s.mu.Unlock()
		return none, newErr(409, "camera is currently moving")
	}
	if !cam.Client.SupportsFocus() {
		s.mu.Unlock()
		return none, newErr(409, "camera doesn't support focus")
	}
	if cam.AutoFocus {
		s.mu.Unlock()
		return none, newErr(409, "camera is in auto-focus mode")
	}
	client := cam.Client
	s.mu.Unlock()

	pos, err := client.GetPosition()
	if err != nil {
		return none, newErr(502, "could not read camera position: %v", err)
	}
	if err := autoFocusOnce(client, point); err != nil {
		return none, newErr(502, "focus failed: %v", err)
	}

	s.mu.Lock()
	if cam := s.findCameraLocked(cameraNum); cam != nil {
		cam.lastModalFocus = time.Now()
	}
	s.mu.Unlock()
	return pos, nil
}

// OneTouchFocus runs a one-touch focus on the camera and, after focusSaveDelay, saves the result on
// the preset, which must be the camera's active preset and the camera must be in manual focus mode.
func (s *Store) OneTouchFocus(cameraNum int, presetID string) error {
	s.mu.Lock()
	cam := s.findCameraLocked(cameraNum)
	if cam == nil {
		s.mu.Unlock()
		return newErr(404, "camera not found")
	}
	preset := s.findPresetLocked(cam, presetID)
	if preset == nil {
		s.mu.Unlock()
		return newErr(404, "preset not found")
	}
	if cam.TriggeringPresetID != nil || cam.ActivePresetID == nil || *cam.ActivePresetID != presetID {
		s.mu.Unlock()
		return newErr(409, "one-touch focus is only available on the active preset")
	}
	if !cam.Client.SupportsFocus() {
		s.mu.Unlock()
		return newErr(409, "camera doesn't support focus")
	}
	if cam.AutoFocus {
		s.mu.Unlock()
		return newErr(409, "camera is in auto-focus mode")
	}
	client := cam.Client
	gen := cam.TriggerGen
	point := preset.FocusPoint
	s.mu.Unlock()

	if err := autoFocusOnce(client, point); err != nil {
		return newErr(502, "one-touch focus failed: %v", err)
	}
	go s.saveFocusLater(cameraNum, presetID, client, gen)
	return nil
}

// ForgetFocus clears a preset's stored focus, with no camera action.
func (s *Store) ForgetFocus(cameraNum int, presetID string) error {
	s.mu.Lock()
	cam := s.findCameraLocked(cameraNum)
	if cam == nil {
		s.mu.Unlock()
		return newErr(404, "camera not found")
	}
	preset := s.findPresetLocked(cam, presetID)
	if preset == nil {
		s.mu.Unlock()
		return newErr(404, "preset not found")
	}
	preset.Focus = nil
	s.mu.Unlock()

	s.broadcast()
	s.onMutate()
	return nil
}

// SetAutoFocus switches the camera's focus mode. It's a camera setting, so nothing is persisted.
func (s *Store) SetAutoFocus(cameraNum int, auto bool) error {
	s.mu.Lock()
	cam := s.findCameraLocked(cameraNum)
	if cam == nil {
		s.mu.Unlock()
		return newErr(404, "camera not found")
	}
	if !cam.Client.SupportsFocus() {
		s.mu.Unlock()
		return newErr(409, "camera doesn't support focus")
	}
	client := cam.Client
	s.mu.Unlock()

	if err := client.SetAutoFocus(auto); err != nil {
		return newErr(502, "could not set focus mode: %v", err)
	}

	s.mu.Lock()
	if cam := s.findCameraLocked(cameraNum); cam != nil {
		cam.AutoFocus = auto
		cam.lastModeCheck = time.Now()
	}
	s.mu.Unlock()
	s.broadcast()
	return nil
}

// refreshFocusModeIfDue re-reads the camera's focus mode if focusModePollInterval has elapsed
// since the last check, and reports whether the cached AutoFocus flag changed. A failed read
// leaves the flag alone.
func (s *Store) refreshFocusModeIfDue(cameraNum int) bool {
	s.mu.Lock()
	cam := s.findCameraLocked(cameraNum)
	if cam == nil || time.Since(cam.lastModeCheck) < focusModePollInterval {
		s.mu.Unlock()
		return false
	}
	cam.lastModeCheck = time.Now()
	client := cam.Client
	s.mu.Unlock()

	if !client.SupportsFocus() {
		return false
	}
	auto, err := client.IsAutoFocus()
	if err != nil {
		return false
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	cam = s.findCameraLocked(cameraNum)
	if cam == nil || cam.AutoFocus == auto {
		return false
	}
	cam.AutoFocus = auto
	return true
}

func (s *Store) QueuePreset(cameraNum int, presetID string, origin string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	cam := s.findCameraLocked(cameraNum)
	if cam == nil {
		return newErr(404, "camera not found")
	}
	preset := s.findPresetLocked(cam, presetID)
	if preset == nil {
		return newErr(404, "preset not found")
	}
	if id := activePresetIDLocked(cam); id != nil && *id == preset.ID {
		return newErr(409, "cannot queue the active preset")
	}
	if cam.TriggeringPresetID != nil && *cam.TriggeringPresetID == preset.ID {
		return newErr(409, "cannot queue a triggering preset")
	}
	cam.Queued = &Queued{PresetID: preset.ID, Origin: origin}
	go s.broadcast()
	return nil
}

func (s *Store) UnqueuePreset(cameraNum int) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	cam := s.findCameraLocked(cameraNum)
	if cam == nil {
		return newErr(404, "camera not found")
	}
	cam.Queued = nil
	go s.broadcast()
	return nil
}

// Multi-group auto-queue modes (Camera.SelectedMode).
const (
	ModeAlternate = "alternate"
	ModeUnion     = "union"
)

// AutoSel is an auto-queue selection: none (all zero), a single group (GroupID), or several groups
// (Mode + GroupIDs).
type AutoSel struct {
	GroupID  *int
	GroupIDs []int
	Mode     string
}

// normalizeSel validates sel against cam's groups: multi mode keeps only existing groups (deduped,
// in list order) and falls back to none if empty; non-multi drops GroupIDs.
func normalizeSel(cam *Camera, sel AutoSel) AutoSel {
	if sel.Mode != ModeAlternate && sel.Mode != ModeUnion {
		return AutoSel{GroupID: sel.GroupID}
	}
	var ids []int
	for _, g := range cam.Groups {
		for _, id := range sel.GroupIDs {
			if g.ID == id {
				ids = append(ids, id)
				break
			}
		}
	}
	if len(ids) == 0 {
		return AutoSel{}
	}
	return AutoSel{GroupIDs: ids, Mode: sel.Mode}
}

func sameSel(a, b AutoSel) bool {
	a.GroupIDs, b.GroupIDs = append([]int{}, a.GroupIDs...), append([]int{}, b.GroupIDs...)
	if (a.GroupID == nil) != (b.GroupID == nil) || (a.GroupID != nil && *a.GroupID != *b.GroupID) {
		return false
	}
	if a.Mode != b.Mode || len(a.GroupIDs) != len(b.GroupIDs) {
		return false
	}
	for i := range a.GroupIDs {
		if a.GroupIDs[i] != b.GroupIDs[i] {
			return false
		}
	}
	return true
}

// selectedGroupsLocked returns the groups auto-queue draws from. Single: that group. Alternate:
// each selected group in list order. Union: one synthetic group holding the deduped union.
func (s *Store) selectedGroupsLocked(cam *Camera) []*Group {
	if cam.SelectedMode == "" {
		if cam.SelectedGroupID == nil {
			return nil
		}
		for _, g := range cam.Groups {
			if g.ID == *cam.SelectedGroupID {
				return []*Group{g}
			}
		}
		return nil
	}
	var groups []*Group
	for _, g := range cam.Groups {
		for _, id := range cam.SelectedGroupIDs {
			if g.ID == id {
				groups = append(groups, g)
				break
			}
		}
	}
	if cam.SelectedMode == ModeAlternate {
		return groups
	}
	seen := map[string]bool{}
	union := &Group{}
	for _, g := range groups {
		for _, id := range g.Members {
			if !seen[id] {
				seen[id] = true
				union.Members = append(union.Members, id)
			}
		}
	}
	return []*Group{union}
}

func (s *Store) SetSelectedGroup(cameraNum int, groupID *int) error {
	return s.SetAutoQueue(cameraNum, AutoSel{GroupID: groupID})
}

// SetAutoQueue changes the camera's auto-queue selection. An auto-queued preset is dropped and
// refilled, except in multi mode where it's kept as long as it's still in the selection (so
// toggling another group on doesn't disturb what's queued).
func (s *Store) SetAutoQueue(cameraNum int, sel AutoSel) error {
	s.mu.Lock()
	cam := s.findCameraLocked(cameraNum)
	if cam == nil {
		s.mu.Unlock()
		return newErr(404, "camera not found")
	}
	sel = normalizeSel(cam, sel)
	if sel.Mode != "" {
		cam.LastMultipleMode = sel.Mode
	}
	prevQueued := cam.Queued
	changed := !sameSel(AutoSel{GroupID: cam.SelectedGroupID, GroupIDs: cam.SelectedGroupIDs, Mode: cam.SelectedMode}, sel)
	cam.SelectedGroupID, cam.SelectedGroupIDs, cam.SelectedMode = sel.GroupID, sel.GroupIDs, sel.Mode
	if changed {
		cam.altLast, cam.altLastGroup = nil, 0
	}

	if sel.GroupID == nil && sel.Mode == "" {
		if prevQueued != nil && prevQueued.Origin == "auto" {
			cam.Queued = nil
		}
		s.mu.Unlock()
		s.broadcast()
		return nil
	}

	if prevQueued != nil && prevQueued.Origin == "auto" && sel.Mode != "" {
		for _, g := range s.selectedGroupsLocked(cam) {
			if containsStr(g.Members, prevQueued.PresetID) {
				if sel.Mode == ModeAlternate && cam.altLastGroup == 0 {
					cam.altLastGroup = g.ID
					cam.altLast = map[int]string{g.ID: prevQueued.PresetID}
				}
				s.mu.Unlock()
				s.broadcast()
				return nil
			}
		}
	}
	if prevQueued == nil || prevQueued.Origin == "auto" {
		cam.Queued = nil
		s.autoQueueFillLocked(cam)
	}
	s.mu.Unlock()
	s.broadcast()
	return nil
}

func containsStr(xs []string, v string) bool {
	for _, x := range xs {
		if x == v {
			return true
		}
	}
	return false
}

// autoQueueFillLocked picks the next preset to auto-queue from the camera's selected group(s). Each
// preset in the group carries a WasTaken bit, set (and reset once the whole group has cycled
// through) in markLive when it actually goes on air.
//
// This runs right after triggering the just-dequeued preset, before that preset has gone live (and
// so before its own WasTaken bit flips), so it's treated as taken here too via reservedID - both to
// exclude it from candidates and to detect a group that's completing its cycle right now.
func (s *Store) autoQueueFillLocked(cam *Camera) {
	if cam.Queued != nil {
		return
	}
	groups := s.selectedGroupsLocked(cam)
	if len(groups) == 0 {
		return
	}

	reservedID := cam.TriggeringPresetID
	if reservedID == nil {
		reservedID = activePresetIDLocked(cam)
	}

	if cam.SelectedMode != ModeAlternate {
		if next := s.pickFromGroupLocked(cam, groups[0], reservedID, reservedID); next != nil {
			cam.Queued = &Queued{PresetID: *next, Origin: "auto"}
		}
		return
	}

	// alternate: rotate through the groups in list order, starting after the last one used
	start := 0
	for i, g := range groups {
		if g.ID == cam.altLastGroup {
			start = i + 1
		}
	}
	for i := 0; i < len(groups); i++ {
		g := groups[(start+i)%len(groups)]
		var ref *string
		if last, ok := cam.altLast[g.ID]; ok {
			ref = &last
		}
		next := s.pickFromGroupLocked(cam, g, reservedID, ref)
		if next == nil && len(g.Members) == 1 {
			next = &g.Members[0] // a lone member just repeats on its turn
		}
		if next == nil {
			continue
		}
		if cam.altLast == nil {
			cam.altLast = map[int]string{}
		}
		cam.altLast[g.ID] = *next
		cam.altLastGroup = g.ID
		cam.Queued = &Queued{PresetID: *next, Origin: "auto"}
		return
	}
}

// pickFromGroupLocked picks one preset from group: the one after seqRef in preset order in sequence
// mode, else a random not-yet-taken one (reservedID counts as taken).
func (s *Store) pickFromGroupLocked(cam *Camera, group *Group, reservedID, seqRef *string) *string {
	if len(group.Members) == 0 {
		return nil
	}
	if cam.IsSequence {
		return s.sequenceNextLocked(cam, group, seqRef)
	}

	cycleComplete := true
	for _, presetID := range group.Members {
		preset := s.findPresetLocked(cam, presetID)
		taken := preset != nil && preset.WasTaken
		if reservedID != nil && *reservedID == presetID {
			taken = true
		}
		if !taken {
			cycleComplete = false
			break
		}
	}

	var candidates []string
	for _, presetID := range group.Members {
		if reservedID != nil && *reservedID == presetID {
			continue
		}
		preset := s.findPresetLocked(cam, presetID)
		if preset == nil {
			continue
		}
		if !cycleComplete && preset.WasTaken {
			continue
		}
		candidates = append(candidates, presetID)
	}
	if len(candidates) == 0 {
		return nil
	}
	pick := candidates[rand.Intn(len(candidates))]
	return &pick
}

// sequenceNextLocked finds the group member that comes right after refID in the camera's preset
// (thumbnail) order, wrapping around to the start. refID need not itself be a group member.
// Returns nil if no member qualifies, e.g. a single-member group whose only member is refID itself.
func (s *Store) sequenceNextLocked(cam *Camera, group *Group, refID *string) *string {
	n := len(cam.Presets)
	if n == 0 {
		return nil
	}
	members := make(map[string]bool, len(group.Members))
	for _, id := range group.Members {
		members[id] = true
	}
	refIdx := -1
	if refID != nil {
		for i, p := range cam.Presets {
			if p.ID == *refID {
				refIdx = i
				break
			}
		}
	}
	for i := 1; i <= n; i++ {
		p := cam.Presets[(refIdx+i)%n]
		if !members[p.ID] {
			continue
		}
		if refID != nil && *refID == p.ID {
			return nil
		}
		id := p.ID
		return &id
	}
	return nil
}

func (s *Store) processOfflive(cameraNum int) {
	s.mu.Lock()
	cam := s.findCameraLocked(cameraNum)
	if cam == nil {
		s.mu.Unlock()
		return
	}
	queued := cam.Queued
	s.mu.Unlock()

	if queued != nil {
		if err := s.TriggerPreset(cameraNum, queued.PresetID); err != nil {
			s.mu.Lock()
			if cam.Queued != nil && cam.Queued.PresetID == queued.PresetID {
				cam.Queued = nil
			}
			s.mu.Unlock()
		}
	}

	s.mu.Lock()
	s.autoQueueFillLocked(cam)
	s.mu.Unlock()
	s.broadcast()
}

// ---- groups ----

func (s *Store) UpdateGroup(cameraNum int, groupID int, name *string, color *string) error {
	s.mu.Lock()
	cam := s.findCameraLocked(cameraNum)
	if cam == nil {
		s.mu.Unlock()
		return newErr(404, "camera not found")
	}
	var group *Group
	for _, g := range cam.Groups {
		if g.ID == groupID {
			group = g
			break
		}
	}
	if group == nil {
		s.mu.Unlock()
		return newErr(404, "group not found")
	}
	if name != nil && *name != "" {
		group.Name = *name
	}
	if color != nil {
		if !validColor(*color) {
			s.mu.Unlock()
			return newErr(400, "color must be #rrggbb")
		}
		group.Color = strings.ToLower(*color)
	}
	s.mu.Unlock()
	go s.broadcast()
	go s.onMutate()
	return nil
}

// SetSequenceMode switches a camera's auto-queue mode (true = sequence, false = random), re-filling
// an auto-queued preset under the new mode.
func (s *Store) SetSequenceMode(cameraNum int, isSequence bool) error {
	s.mu.Lock()
	cam := s.findCameraLocked(cameraNum)
	if cam == nil {
		s.mu.Unlock()
		return newErr(404, "camera not found")
	}
	if cam.IsSequence != isSequence {
		cam.IsSequence = isSequence
		if cam.Queued != nil && cam.Queued.Origin == "auto" {
			cam.Queued = nil
		}
		s.autoQueueFillLocked(cam)
	}
	s.mu.Unlock()
	go s.broadcast()
	go s.onMutate()
	return nil
}

// AddGroup appends a new default-named, auto-colored group (up to MaxGroups).
func (s *Store) AddGroup(cameraNum int) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	cam := s.findCameraLocked(cameraNum)
	if cam == nil {
		return newErr(404, "camera not found")
	}
	if len(cam.Groups) >= MaxGroups {
		return newErr(400, "a camera can have at most %d groups", MaxGroups)
	}
	newGroupLocked(cam)
	go s.broadcast()
	go s.onMutate()
	return nil
}

// DeleteGroup removes a group and its membership. Scenes that auto-queued from it and the
// camera's selection (plus any auto-queued preset) are cleared.
func (s *Store) DeleteGroup(cameraNum int, groupID int) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	cam := s.findCameraLocked(cameraNum)
	if cam == nil {
		return newErr(404, "camera not found")
	}
	idx := -1
	for i, g := range cam.Groups {
		if g.ID == groupID {
			idx = i
			break
		}
	}
	if idx < 0 {
		return newErr(404, "group not found")
	}
	cam.Groups = append(cam.Groups[:idx], cam.Groups[idx+1:]...)
	s.scrubSceneGroupLocked(cameraNum, groupID)
	if cam.SelectedGroupID != nil && *cam.SelectedGroupID == groupID {
		cam.SelectedGroupID = nil
		if cam.Queued != nil && cam.Queued.Origin == "auto" {
			cam.Queued = nil
		}
	}
	if cam.SelectedMode != "" && containsInt(cam.SelectedGroupIDs, groupID) {
		cam.SelectedGroupIDs = removeInt(cam.SelectedGroupIDs, groupID)
		delete(cam.altLast, groupID)
		if cam.altLastGroup == groupID {
			cam.altLastGroup = 0
		}
		if len(cam.SelectedGroupIDs) == 0 {
			cam.SelectedMode = ""
		}
		if cam.Queued != nil && cam.Queued.Origin == "auto" {
			cam.Queued = nil
			s.autoQueueFillLocked(cam)
		}
	}
	go s.broadcast()
	go s.onMutate()
	return nil
}

func (s *Store) SetGroupMember(cameraNum int, groupID int, presetID string, inGroup bool) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	cam := s.findCameraLocked(cameraNum)
	if cam == nil {
		return newErr(404, "camera not found")
	}
	var group *Group
	for _, g := range cam.Groups {
		if g.ID == groupID {
			group = g
			break
		}
	}
	if group == nil {
		return newErr(404, "group not found")
	}
	if s.findPresetLocked(cam, presetID) == nil {
		return newErr(404, "preset not found")
	}

	existingIdx := -1
	for i, id := range group.Members {
		if id == presetID {
			existingIdx = i
			break
		}
	}
	if !inGroup {
		if existingIdx >= 0 {
			group.Members = append(group.Members[:existingIdx], group.Members[existingIdx+1:]...)
		}
	} else if existingIdx < 0 {
		group.Members = append(group.Members, presetID)
	}
	go s.broadcast()
	go s.onMutate()
	return nil
}

// ---- ATEM tally wiring ----

// ApplyTally reconciles a new tally snapshot against the camera roster. Cameras leaving "live",
// after a short grace period (mirroring the old fake-ATEM's crossfade pause), fire any queued
// preset and refill the group's auto-queue.
func (s *Store) ApplyTally(ts atem.TallyState) {
	liveSet := map[uint16]bool{}
	for _, src := range ts.Live {
		liveSet[src] = true
	}
	previewSet := map[uint16]bool{}
	for _, src := range ts.Preview {
		previewSet[src] = true
	}

	type change struct {
		cam  *Camera
		from string
		to   string
	}
	var changes []change

	sort.Slice(ts.Live, func(i, j int) bool { return ts.Live[i] < ts.Live[j] })
	s.mu.Lock()
	liveChanged := !slices.Equal(s.lastTally.Live, ts.Live)
	s.lastTally = ts
	for _, cam := range s.cameras {
		if cam.IsHidden {
			continue
		}
		to := "none"
		if liveSet[uint16(cam.CameraNum)] {
			to = "live"
		} else if previewSet[uint16(cam.CameraNum)] {
			to = "preview"
		}
		if to != cam.Status {
			changes = append(changes, change{cam: cam, from: cam.Status, to: to})
		}
	}
	s.mu.Unlock()

	if liveChanged {
		s.broadcast()
	}

	for _, ch := range changes {
		switch {
		case ch.to == "live":
			s.markLive(ch.cam)
		case ch.from == "live":
			s.markOffLive(ch.cam, ch.to)
		default:
			s.mu.Lock()
			ch.cam.Status = ch.to
			s.mu.Unlock()
			s.broadcast()
		}
	}
}

// reconcileCameraTally recomputes a single camera's status against the last known tally
// snapshot. It's used when a camera is newly added/unhidden, since that doesn't come with a
// fresh ATEM tally event to trigger ApplyTally.
func (s *Store) reconcileCameraTally(cam *Camera) {
	s.mu.Lock()
	ts := s.lastTally
	from := cam.Status
	s.mu.Unlock()

	source := uint16(cam.CameraNum)
	to := "none"
	for _, src := range ts.Live {
		if src == source {
			to = "live"
			break
		}
	}
	if to == "none" {
		for _, src := range ts.Preview {
			if src == source {
				to = "preview"
				break
			}
		}
	}
	if to == from {
		return
	}
	switch {
	case to == "live":
		s.markLive(cam)
	case from == "live":
		s.markOffLive(cam, to)
	default:
		s.mu.Lock()
		cam.Status = to
		s.mu.Unlock()
		s.broadcast()
	}
}

func (s *Store) markLive(cam *Camera) {
	s.mu.Lock()
	cam.Status = "live"
	activeID := activePresetIDLocked(cam)
	if activeID != nil {
		if preset := s.presetsByID[*activeID]; preset != nil {
			preset.WasTaken = true
			s.resetGroupCycleIfCompleteLocked(cam, preset.ID)
		}
	}
	s.mu.Unlock()
	s.broadcast()
}

// resetGroupCycleIfCompleteLocked clears WasTaken for every member of the camera's selected group
// once takenID (just marked taken) is the last one needed to complete the cycle, so the group
// starts a fresh round next time.
func (s *Store) resetGroupCycleIfCompleteLocked(cam *Camera, takenID string) {
	for _, group := range s.selectedGroupsLocked(cam) {
		if !containsStr(group.Members, takenID) {
			continue
		}
		complete := true
		for _, presetID := range group.Members {
			if preset := s.findPresetLocked(cam, presetID); preset == nil || !preset.WasTaken {
				complete = false
				break
			}
		}
		if !complete {
			continue
		}
		for _, presetID := range group.Members {
			if preset := s.findPresetLocked(cam, presetID); preset != nil {
				preset.WasTaken = false
			}
		}
	}
}

func containsInt(xs []int, v int) bool {
	for _, x := range xs {
		if x == v {
			return true
		}
	}
	return false
}

func (s *Store) markOffLive(cam *Camera, to string) {
	s.mu.Lock()
	cam.Status = to
	cameraNum := cam.CameraNum
	s.mu.Unlock()
	s.broadcast()
	time.AfterFunc(50*time.Millisecond, func() { s.processOfflive(cameraNum) })
}
