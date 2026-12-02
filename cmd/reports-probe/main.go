// reports-probe compares bounded admin activity shapes against a live tenant.
// It writes only to a new disposable group whose name has the approved prefix.
package main

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"os"
	"os/signal"
	"slices"
	"strings"
	"syscall"
	"time"

	"github.com/misfitdev/floci-gws/internal/probegroup"

	"golang.org/x/oauth2/google"
	directory "google.golang.org/api/admin/directory/v1"
	reports "google.golang.org/api/admin/reports/v1"
	"google.golang.org/api/option"
)

func main() {
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func run() error {
	signalCtx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	ctx, cancel := context.WithTimeout(signalCtx, 3*time.Minute)
	defer cancel()
	admin := os.Getenv("FLOCI_GWS_LIVE_ADMIN_EMAIL")
	_, domain, ok := strings.Cut(admin, "@")
	if !ok || domain == "" {
		return fmt.Errorf("FLOCI_GWS_LIVE_ADMIN_EMAIL is required")
	}
	key, err := os.ReadFile(os.Getenv("GOOGLE_APPLICATION_CREDENTIALS"))
	if err != nil {
		return err
	}
	cfg, err := google.JWTConfigFromJSON(key, directory.AdminDirectoryGroupScope, reports.AdminReportsAuditReadonlyScope)
	if err != nil {
		return err
	}
	cfg.Subject = admin
	client := option.WithTokenSource(cfg.TokenSource(ctx))
	dir, err := directory.NewService(ctx, client)
	if err != nil {
		return err
	}
	rep, err := reports.NewService(ctx, client)
	if err != nil {
		return err
	}
	if _, err := rep.Activities.List("all", "admin").EventName("CREATE_GROUP").MaxResults(1).Context(ctx).Do(); err != nil {
		return fmt.Errorf("Reports read scope: %w", err)
	}
	return probe(ctx, dir, rep, domain, func(ctx context.Context) (*directory.Service, error) {
		return directory.NewService(ctx, option.WithTokenSource(cfg.TokenSource(ctx)))
	})
}

// cleanupDelay spaces lookups of an unconfirmed create while it propagates;
// unconfirmedCleanup bounds how long they continue.
var (
	cleanupDelay       = 5 * time.Second
	unconfirmedCleanup = 2 * time.Minute
)

var expectedEvents = []string{"CREATE_GROUP", "CHANGE_GROUP_NAME", "CHANGE_GROUP_DESCRIPTION"}

func probe(ctx context.Context, dir *directory.Service, rep *reports.Service, domain string,
	cleanupService func(context.Context) (*directory.Service, error),
) (runErr error) {
	started := time.Now().UTC()
	name := "floci-gcp-audit-" + strings.ToLower(rand.Text())
	address := name + "@" + domain
	group, err := dir.Groups.Insert(&directory.Group{Email: address, Name: name}).Context(ctx).Do()
	if err != nil {
		if !probegroup.CreateOutcomeUnknown(err) {
			return probegroup.CreateError(address, err)
		}
		cleanupCtx, cancel := context.WithTimeout(context.Background(), unconfirmedCleanup)
		defer cancel()
		cleanupAPI, cleanupErr := cleanupService(cleanupCtx)
		if cleanupErr != nil {
			return errors.Join(probegroup.CreateError(address, err), cleanupErr)
		}
		return probegroup.CreateFailed(cleanupCtx, cleanupAPI, address, name, cleanupDelay, err)
	}
	defer func() {
		cleanupCtx, cancel := context.WithTimeout(context.Background(), time.Minute)
		defer cancel()
		api, err := cleanupService(cleanupCtx)
		if err == nil {
			err = probegroup.Delete(cleanupCtx, api, group.Id, []string{address}, 5*time.Second)
		}
		if err != nil {
			runErr = errors.Join(runErr, fmt.Errorf("cleanup disposable group %s: %w", address, err))
		}
	}()
	if err := probegroup.Wait(ctx, 8*time.Second); err != nil {
		return err
	}
	if err := patchConvergedGroup(ctx, dir, group.Id, name); err != nil {
		return fmt.Errorf("patch disposable group: %w", err)
	}
	seen := map[string]bool{}
	for {
		if err := probegroup.Wait(ctx, 5*time.Second); err != nil {
			var missing []string
			for _, name := range expectedEvents {
				if !seen[name] {
					missing = append(missing, name)
				}
			}
			return fmt.Errorf("group activity %v not visible for %s: %w", missing, address, err)
		}
		for _, name := range expectedEvents {
			if seen[name] {
				continue
			}
			call := rep.Activities.List("all", "admin").EventName(name).
				StartTime(started.Add(-time.Minute).Format(time.RFC3339)).
				Filters("GROUP_EMAIL==" + address).MaxResults(100)
			if err := call.Pages(ctx, func(page *reports.Activities) error {
				for _, activity := range page.Items {
					if activity == nil {
						continue
					}
					for _, event := range activity.Events {
						if !eventMatchesGroup(event, address) || seen[event.Name] {
							continue
						}
						seen[event.Name] = true
						var caller string
						if activity.Actor != nil {
							caller = activity.Actor.CallerType
						}
						fmt.Printf("event=%s type=%s actor=%s parameters=", event.Name, event.Type, caller)
						for _, parameter := range event.Parameters {
							if parameter != nil {
								fmt.Printf("%s,", parameter.Name)
							}
						}
						fmt.Println()
					}
				}
				return nil
			}); err != nil {
				return fmt.Errorf("Reports readback for %s: %w", name, err)
			}
		}
		if len(seen) == len(expectedEvents) {
			return nil
		}
	}
}

func eventMatchesGroup(event *reports.ActivityEvents, email string) bool {
	return event != nil && slices.Contains(expectedEvents, event.Name) &&
		slices.ContainsFunc(event.Parameters, func(p *reports.ActivityEventsParameters) bool {
			return p != nil && p.Name == "GROUP_EMAIL" && strings.EqualFold(p.Value, email)
		})
}

func patchConvergedGroup(ctx context.Context, dir *directory.Service, id, name string) error {
	var last error
	for attempt := 0; attempt < 6; attempt++ {
		_, last = dir.Groups.Patch(id, &directory.Group{Name: name + "-renamed", Description: "audit probe"}).Context(ctx).Do()
		if last == nil {
			return nil
		}
		if attempt < 5 {
			if err := probegroup.Wait(ctx, 5*time.Second); err != nil {
				return errors.Join(last, err)
			}
		}
	}
	return last
}
