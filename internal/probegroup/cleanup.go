// Package probegroup removes disposable Directory groups owned by a probe run.
package probegroup

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"time"

	directory "google.golang.org/api/admin/directory/v1"
	"google.golang.org/api/googleapi"
)

func Wait(ctx context.Context, delay time.Duration) error {
	timer := time.NewTimer(delay)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return ctx.Err()
	}
}

// Delete requires the ID returned by this run's create and an exact expected
// email. Expected emails include any rename attempted by this run.
func Delete(ctx context.Context, api *directory.Service, id string, addresses []string, delay time.Duration) error {
	if id == "" || len(addresses) == 0 {
		return errors.New("cleanup requires a created group ID and expected address")
	}
	var last error
	deleteUncertain := false
	for attempt := 0; attempt < 6; attempt++ {
		group, err := api.Groups.Get(id).Context(ctx).Do()
		if deleteUncertain && isStatus(err, http.StatusNotFound) {
			return nil
		}
		if err == nil {
			if group == nil || group.Id != id || !slices.Contains(addresses, group.Email) {
				return fmt.Errorf("cleanup refused for group %q: ID or email did not match the probe fixture", id)
			}
			err = api.Groups.Delete(id).Context(ctx).Do()
			if err == nil {
				return nil
			}
			var status *googleapi.Error
			deleteUncertain = deleteUncertain || !errors.As(err, &status) || status.Code >= 500
		}
		var status *googleapi.Error
		if errors.As(err, &status) {
			if status.Code < 500 && status.Code != http.StatusNotFound && status.Code != http.StatusTooManyRequests {
				return err
			}
		}
		last = err
		if attempt < 5 {
			if err := Wait(ctx, delay); err != nil {
				return errors.Join(last, err)
			}
		}
	}
	return last
}

// CreateOutcomeUnknown reports whether a failed create may still have
// committed: transport failures, undecodable responses, and 5xx responses do
// not prove that the server rejected the request.
func CreateOutcomeUnknown(err error) bool {
	var status *googleapi.Error
	return err != nil && (!errors.As(err, &status) || status.Code >= 500)
}

// CreateError names the requested address and, when the create may have
// committed, asks for manual verification.
func CreateError(address string, err error) error {
	if CreateOutcomeUnknown(err) {
		return fmt.Errorf("create disposable group %s: outcome unknown, verify manually whether it exists: %w", address, err)
	}
	return fmt.Errorf("create disposable group %s: %w", address, err)
}

// CreateFailed reports a failed create. When the create may have committed it
// runs DeleteUnconfirmed and says whether cleanup removed the group or the
// address still needs manual verification.
func CreateFailed(ctx context.Context, api *directory.Service, address, name string, delay time.Duration, err error) error {
	if !CreateOutcomeUnknown(err) {
		return CreateError(address, err)
	}
	if cleanupErr := DeleteUnconfirmed(ctx, api, address, name, delay); cleanupErr != nil {
		return errors.Join(CreateError(address, err), cleanupErr)
	}
	return fmt.Errorf("create disposable group %s: outcome unknown; cleanup found and deleted it: %w", address, err)
}

// UnconfirmedRetryInterval is the minimum spacing between lookups of a group
// whose create outcome is unknown. Callers pacing in local mode pass a zero
// delay, but a committed create can still be finishing.
var UnconfirmedRetryInterval = 2 * time.Second

// unconfirmedWindow bounds lookups when ctx carries no deadline.
const unconfirmedWindow = 2 * time.Minute

// DeleteUnconfirmed removes a group whose create returned no confirmed
// identity. It deletes only a group whose primary email and run-unique name
// both match the create request; otherwise the address is reported for manual
// verification.
func DeleteUnconfirmed(ctx context.Context, api *directory.Service, address, name string, delay time.Duration) error {
	if _, ok := ctx.Deadline(); !ok {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, unconfirmedWindow)
		defer cancel()
	}
	interval := max(delay, UnconfirmedRetryInterval)
	// Stop looking up early enough to verify and delete a group found on the
	// last lookup: a 404 does not prove absence while a create propagates.
	lookupCtx := ctx
	if deadline, ok := ctx.Deadline(); ok {
		var cancel context.CancelFunc
		lookupCtx, cancel = context.WithDeadline(ctx, deadline.Add(-time.Until(deadline)/4))
		defer cancel()
	}
	var last error
	for {
		group, err := api.Groups.Get(address).Context(lookupCtx).Do()
		if err == nil {
			if group == nil || group.Id == "" || !strings.EqualFold(group.Email, address) || group.Name != name {
				return fmt.Errorf("group %s resolves without this run's identity; verify it manually", address)
			}
			if err := Delete(ctx, api, group.Id, []string{group.Email}, delay); err != nil {
				return fmt.Errorf("delete unconfirmed group %s: %w", address, err)
			}
			return nil
		}
		last = err
		var status *googleapi.Error
		if errors.As(err, &status) && status.Code < 500 && status.Code != http.StatusNotFound && status.Code != http.StatusTooManyRequests {
			break
		}
		if err := Wait(lookupCtx, interval); err != nil {
			last = errors.Join(last, err)
			break
		}
	}
	return fmt.Errorf("could not confirm whether group %s was created; verify it manually: %w", address, last)
}

func isStatus(err error, status int) bool {
	var response *googleapi.Error
	return errors.As(err, &response) && response.Code == status
}
