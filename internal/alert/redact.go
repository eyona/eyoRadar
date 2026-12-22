package alert

import (
	"errors"
	"fmt"
	"net/url"
)

// WithoutURL drops the URL from a failed request's error. net/http reports a
// network failure as `Get "https://…?pass=…": dial tcp: …`, and the URL may
// carry a credential — Free Mobile's key in the query, a gateway's
// user:password, a healthchecks UUID — that would then reach the journal and
// the admin's "Send test" result. What remains still says what went wrong.
func WithoutURL(err error) error {
	var ue *url.Error
	if errors.As(err, &ue) {
		return fmt.Errorf("%s: %w", ue.Op, ue.Err)
	}
	return err
}
