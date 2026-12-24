# 0.9.0

- added positional focus
- added dashed border for last active preset
- added ability to toggle auto-focus mode

# 0.8.2

- obsbot tail 2 cameras can now read the zoom value (for real this time)
- fixed scenes modal being narrow on safari
- added atem history to navbar

# 0.8.1

- obsbot tail 2 cameras can now read the zoom value
- re-worked how focus is stored/utilized

# 0.8.0

- added limited support for the obsbot tail 2 cameras
- one-touch focus is less delayed
- previewed camera has a subtle background color


# 0.7.0

- improved focus behavior
  - now performes a one-touch focus when a preset becomes active
  - added the ability to "lock focus", where the current focus setting becomes part of the preset and no one-touch focus happens.
- added scenes
- improvements to groups
  - you can now auto-queue multiple groups... either alternate between in group, or essentially combine the groups
  - simplified adding/removing groups
- live camera is even more obvious
- atem connection more eager to reconnect (5s instead of 10s)

# 0.6.0

- camera column shows an "A" badge if the camera is in auto focus mode
- presets can now be dragged to reorder on the main page
- minor visual improvements
  - active state is a lighter pink
  - auto-queue on is more obvious
  - live camera is more obvious
  - added preset hover effect
  - fixed safari visual differences
- manually triggering the queued preset now auto-queues a preset (if autoqueue enabled)
- config preview now show thumbnails if any are available
- when there's duplicate presets, the triggered one will be pink
- The new preset modal and rename preset modal now auto-focuses the input