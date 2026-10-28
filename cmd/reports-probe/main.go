// reports-probe compares bounded admin activity shapes against a live tenant.
// It writes only to a new disposable group whose name has the approved prefix.
package main

import (
	"context"
	"fmt"
	"os"
	"strings"
	"time"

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
	ctx := context.Background()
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
	if _, err := rep.Activities.List("all", "admin").EventName("CREATE_GROUP").MaxResults(1).Do(); err != nil {
		return fmt.Errorf("Reports read scope: %w", err)
	}
	if err := cleanupPreviousProbe(dir, domain); err != nil {
		return err
	}
	stamp := time.Now().UTC().Format("20060102-150405")
	name := "floci-gcp-audit-" + stamp
	group, err := dir.Groups.Insert(&directory.Group{Email: name + "@" + domain, Name: name}).Do()
	if err != nil {
		return fmt.Errorf("create disposable group: %w", err)
	}
	defer func() {
		if err := deleteConvergedGroup(dir, group.Id); err != nil {
			fmt.Fprintln(os.Stderr, "cleanup disposable group:", err)
		}
	}()
	time.Sleep(8 * time.Second)
	if err := patchConvergedGroup(dir, group.Id, name); err != nil {
		return fmt.Errorf("patch disposable group: %w", err)
	}
	seen := map[string]bool{}
	for attempt := 0; attempt < 6; attempt++ {
		time.Sleep(5 * time.Second)
		activities, err := rep.Activities.List("all", "admin").StartTime(time.Now().Add(-3 * time.Minute).Format(time.RFC3339)).MaxResults(100).Do()
		if err != nil {
			return fmt.Errorf("Reports readback: %w", err)
		}
		for _, activity := range activities.Items {
			for _, event := range activity.Events {
				if !strings.Contains(fmt.Sprint(event), group.Id) && !strings.Contains(fmt.Sprint(event), group.Email) {
					continue
				}
				if seen[event.Name] {
					continue
				}
				seen[event.Name] = true
				fmt.Printf("event=%s type=%s actor=%s parameters=", event.Name, event.Type, activity.Actor.CallerType)
				for _, parameter := range event.Parameters {
					fmt.Printf("%s,", parameter.Name)
				}
				fmt.Println()
			}
		}
		if seen["CREATE_GROUP"] && seen["CHANGE_GROUP_NAME"] && seen["CHANGE_GROUP_DESCRIPTION"] {
			return nil
		}
	}
	return fmt.Errorf("not all group activity types visible after 30 seconds")
}

func patchConvergedGroup(dir *directory.Service, id, name string) error {
	var last error
	for attempt := 0; attempt < 6; attempt++ {
		_, last = dir.Groups.Patch(id, &directory.Group{Name: name + "-renamed", Description: "audit probe"}).Do()
		if last == nil {
			return nil
		}
		time.Sleep(5 * time.Second)
	}
	return last
}

func deleteConvergedGroup(dir *directory.Service, id string) error {
	var last error
	for attempt := 0; attempt < 6; attempt++ {
		last = dir.Groups.Delete(id).Do()
		if last == nil {
			return nil
		}
		time.Sleep(5 * time.Second)
	}
	return last
}

func cleanupPreviousProbe(dir *directory.Service, domain string) error {
	groups, err := dir.Groups.List().Domain(domain).Do()
	if err != nil {
		return err
	}
	prefix := "floci-gcp-audit-" + time.Now().UTC().Format("20060102") + "-"
	for _, group := range groups.Groups {
		if strings.HasPrefix(group.Name, prefix) && strings.HasPrefix(group.Email, prefix) {
			if err := deleteConvergedGroup(dir, group.Id); err != nil {
				return fmt.Errorf("cleanup earlier disposable group: %w", err)
			}
			fmt.Println("cleaned earlier disposable audit group")
		}
	}
	return nil
}
