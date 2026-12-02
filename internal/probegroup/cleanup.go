// Package probegroup removes disposable Directory groups owned by a probe run.
package probegroup

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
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

func isStatus(err error, status int) bool {
	var response *googleapi.Error
	return errors.As(err, &response) && response.Code == status
}
