# Unreleased

## Changed

- Search is focused on startup, so typing filters targets immediately. Press Escape to use browse shortcuts.
- `ui.quit_after_ssh: true` exits `wgt` after you log out of an SSH session instead of returning to the target list.
- `ctrl+j` and `ctrl+k` move the target selection down and up while search is focused.

## Fixed

- The animated overview holds each screen for five seconds. All three media formats use explicit scene durations so slow capture cannot make the overview race through its screens.

## Documentation

- Shortened the README and consolidated configuration, keyboard controls, and connection workflows in the docs site.
- Added architecture and contributor guides. Archived the v1 specification as historical material and kept the former capture-guide URL as a pointer.
