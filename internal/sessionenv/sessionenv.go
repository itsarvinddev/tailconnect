// Package sessionenv restores the graphical session's environment variables
// when TailConnect is started outside the desktop session, for example from a
// service manager, a remote shell or an updater.
//
// Capture, the overlay, virtual displays and the clipboard all pick their
// Linux backend from these variables. Without them a Wayland desktop is
// mistaken for X11 or a headless machine, and the clipboard falls back to
// polling, which makes the GNOME dock flicker.
package sessionenv

// Repair fills in missing session variables from the user's session manager
// and returns the names it set. It changes nothing when the process already
// knows its display, and it never replaces a variable that is set.
func Repair() []string {
	return repairPlatform()
}
