package check

import (
	"crypto/x509"
	"fmt"
	"time"
)

// certExpiry separates two conditions the TLS handshake alone does not:
// a certificate ALREADY past NotAfter is a real failure
// (reachable when verification is relaxed, or on clock skew), while one
// merely APPROACHING expiry within warn is a warning — the service works
// today, someone must act before it stops. Reporting the latter as a failure
// would declare a working service down, skew the availability figures and
// burn retries on a condition no retry can fix.
//
// warn == 0 disables the approaching-expiry warning; the already-expired
// failure always applies. Shared by the http and mail (smtp/imap/pop) probes
// so the expiry semantics stay identical.
func certExpiry(certs []*x509.Certificate, warn time.Duration) (failMsg, warnMsg string) {
	if len(certs) == 0 {
		return "", ""
	}
	notAfter := certs[0].NotAfter
	left := time.Until(notAfter)
	if left <= 0 {
		return fmt.Sprintf("TLS certificate expired on %s", notAfter.Format("2006-01-02")), ""
	}
	if warn > 0 && left < warn {
		return "", fmt.Sprintf("TLS certificate expires in %s (%s)",
			formatDays(left), notAfter.Format("2006-01-02"))
	}
	return "", ""
}
