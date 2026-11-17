package v4l

import "strings"

// probeAutoTargets is the CLOSED list of driver/device combinations on
// which the MUTATING usage probe (ProbeBusy) may run AUTOMATICALLY
// (config.Prefs.ProbeKnownCompatible, D020). The verified property — S_FMT
// answers EBUSY while any fd streams and the byte-identical write-back is
// otherwise harmless — was measured on exactly this hardware (D013/D014:
// AVerMedia PW513 over uvcvideo); it must NOT be generalized to other
// drivers or devices. New entries are added only after the same build-tag
// verification pass has been run against the concrete hardware, each
// recorded in docs/DECISION_LOG.md.
//
// card is matched case-insensitively as a substring of the QUERYCAP card
// string (uvcvideo reports the USB product name there), so firmware-varying
// prefixes do not break the match while the device model still anchors it.
var probeAutoTargets = []struct{ driver, card string }{
	{driver: "uvcvideo", card: "pw513"},
}

// ProbeAutoCompatible reports whether (driver, card) is an explicitly
// verified combination for automatic usage probing. Anything unknown —
// including empty strings when QUERYCAP was unavailable — is NOT
// compatible: unverified hardware gets passive indications only and is
// never probed automatically (D020). Wired into app.Options via
// cmd/v4lens; unit tests inject their own policy.
func ProbeAutoCompatible(driver, card string) bool {
	drv, crd := strings.ToLower(driver), strings.ToLower(card)

	for _, t := range probeAutoTargets {
		if drv == t.driver && strings.Contains(crd, t.card) {
			return true
		}
	}

	return false
}
