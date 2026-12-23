package signaling

import (
	"log"
	"strings"

	"github.com/itsarvinddev/tailconnect/internal/updater"
)

const (
	reloadMessage  = "TailConnect couldn't read that request. Reload the window and try again."
	tryAgain       = "Something went wrong on this computer. Try again."
	connectMessage = "Couldn't connect. Check that the other computer is on and connected, then try again."
	sharingMessage = "Screen sharing couldn't start. Try again, or quit TailConnect and open it again."
)

var internalErrorMessages = map[string]string{
	"invalid_json":           reloadMessage,
	"invalid_base64":         reloadMessage,
	"audit_query_failed":     "Couldn't load the activity list. Try again.",
	"browser_open_failed":    "Couldn't open your web browser. Copy the link and open it yourself.",
	"close_failed":           tryAgain,
	"config_failed":          "Couldn't save this setting. Try again.",
	"disconnect_failed":      "Couldn't disconnect. Try again.",
	"display_failed":         "Couldn't change the display. Try again.",
	"listen_failed":          "Couldn't turn this on because the network port is unavailable. Turn off other apps that share this computer, then try again.",
	"local_desc_failed":      sharingMessage,
	"offer_failed":           sharingMessage,
	"offer_send_failed":      sharingMessage,
	"rtc_init_failed":        sharingMessage,
	"track_init_failed":      sharingMessage,
	"track_add_failed":       sharingMessage,
	"audio_track_failed":     sharingMessage,
	"audio_track_add_failed": sharingMessage,
	"login_failed":           "Couldn't start the Tailscale sign-in. Check the internet connection and try again.",
	"panic_revoke_failed":    "Couldn't stop remote control. Close the session to stop it.",
	"passphrase_failed":      "Couldn't save the password. Try again.",
	"peer_delete_failed":     "Couldn't remove this computer. Try again.",
	"peer_save_failed":       "Couldn't save this computer. Try again.",
	"peers_query_failed":     "Couldn't load your computers. Try again.",
	"peers_unavailable":      "Your computers can't be listed yet. Check that Tailscale is signed in.",
	"persist_failed":         "Couldn't save this setting. Try again.",
	"privacy_failed":         "Couldn't change the privacy screen. Try again.",
	"revoke_failed":          "Couldn't end the existing sessions. Try again.",
	"rotate_failed":          "Couldn't create a new code. Try again.",
	"settings_open_failed":   "Couldn't open system settings. Open them yourself to allow access.",
	"tailcat_connect_failed": connectMessage,
	"tailcat_start_failed":   "Couldn't turn on Tailcat. Check the internet connection and try again.",
	"wake_failed":            "Couldn't send the wake-up signal. Try again.",
}

func plainErrorMessage(code, msg string) string {
	plain, internal := internalErrorMessages[code]
	if !internal && code == "funnel_error" && strings.Contains(msg, "tsnet") {
		plain, internal = "Couldn't turn on the public link. Try again.", true
	}
	if !internal || plain == msg {
		return msg
	}
	log.Printf("[API] %s: %s", code, updater.SanitizeDetail(msg))
	return plain
}
