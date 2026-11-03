package server_test

import (
	"context"
	"encoding/json"
	"errors"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/misfitdev/floci-gws/internal/server"
	directory "google.golang.org/api/admin/directory/v1"
	"google.golang.org/api/cloudidentity/v1"
	"google.golang.org/api/googleapi"
	"google.golang.org/api/option"
)

func TestOfficialCloudIdentityGroupLabels(t *testing.T) {
	srv := httptest.NewServer(server.Handler())
	defer srv.Close()
	options := []option.ClientOption{option.WithEndpoint(srv.URL + "/"), option.WithoutAuthentication()}
	dir, err := directory.NewService(context.Background(), options...)
	if err != nil {
		t.Fatal(err)
	}
	identity, err := cloudidentity.NewService(context.Background(), options...)
	if err != nil {
		t.Fatal(err)
	}
	group, err := dir.Groups.Insert(&directory.Group{Email: "security@example.test", Name: "Security"}).Do()
	if err != nil {
		t.Fatal(err)
	}
	lookup, err := identity.Groups.Lookup().GroupKeyId(group.Email).Do()
	if err != nil || lookup.Name != "groups/"+group.Id {
		t.Fatalf("lookup: %#v, %v", lookup, err)
	}
	before, err := identity.Groups.Get(lookup.Name).Do()
	if err != nil || before.GroupKey.Id != group.Email || len(before.Labels) != 1 {
		t.Fatalf("initial group: %#v, %v", before, err)
	}
	labels := map[string]string{
		"cloudidentity.googleapis.com/groups.discussion_forum": "",
		"cloudidentity.googleapis.com/groups.security":         "",
	}
	op, err := identity.Groups.Patch(lookup.Name, &cloudidentity.Group{Labels: labels}).UpdateMask("labels").Do()
	if err != nil || !op.Done {
		t.Fatalf("patch: %#v, %v", op, err)
	}
	var operationGroup cloudidentity.Group
	if err := json.Unmarshal(op.Response, &operationGroup); err != nil || operationGroup.Name != lookup.Name || len(operationGroup.Labels) != 2 {
		t.Fatalf("completed operation resource: %#v, %v", operationGroup, err)
	}
	after, err := identity.Groups.Get(lookup.Name).Do()
	if err != nil || len(after.Labels) != 2 {
		t.Fatalf("label readback: %#v, %v", after, err)
	}
	_, err = identity.Groups.Patch(lookup.Name, &cloudidentity.Group{Labels: map[string]string{"cloudidentity.googleapis.com/groups.security": ""}}).UpdateMask("labels").Do()
	var apiErr *googleapi.Error
	if !errors.As(err, &apiErr) || apiErr.Code != 400 {
		t.Fatalf("missing required label: %v", err)
	}
	after, err = identity.Groups.Get(lookup.Name).Do()
	if err != nil || len(after.Labels) != 2 {
		t.Fatalf("rejected patch changed labels: %#v, %v", after, err)
	}
	if err := dir.Groups.Delete(group.Id).Do(); err != nil {
		t.Fatal(err)
	}
	_, err = identity.Groups.Get(lookup.Name).Do()
	if !errors.As(err, &apiErr) || apiErr.Code != 403 {
		t.Fatalf("deleted group: %v", err)
	}
	_, err = identity.Groups.Lookup().GroupKeyId(group.Email).Do()
	if !errors.As(err, &apiErr) || apiErr.Code != 403 {
		t.Fatalf("deleted group lookup: %v", err)
	}
	_, err = identity.Groups.Create(&cloudidentity.Group{DisplayName: "unsupported"}).Do()
	if !errors.As(err, &apiErr) || apiErr.Code != 501 {
		t.Fatalf("unsupported create: %v", err)
	}
}

func TestOfficialCloudIdentityPatchContractAndSecurityMembership(t *testing.T) {
	srv := httptest.NewServer(server.Handler())
	defer srv.Close()
	opts := []option.ClientOption{option.WithEndpoint(srv.URL + "/"), option.WithoutAuthentication()}
	dir, err := directory.NewService(context.Background(), opts...)
	if err != nil {
		t.Fatal(err)
	}
	identity, err := cloudidentity.NewService(context.Background(), opts...)
	if err != nil {
		t.Fatal(err)
	}
	parent, err := dir.Groups.Insert(&directory.Group{Email: "parent@example.test", Name: "Parent", Description: "Original"}).Do()
	if err != nil {
		t.Fatal(err)
	}
	child, err := dir.Groups.Insert(&directory.Group{Email: "child@example.test", Name: "Child"}).Do()
	if err != nil {
		t.Fatal(err)
	}
	parentName, childName := "groups/"+parent.Id, "groups/"+child.Id
	if _, err := dir.Members.Insert(parent.Id, &directory.Member{Email: child.Email, Type: "GROUP"}).Do(); err != nil {
		t.Fatal(err)
	}
	labels := map[string]string{"cloudidentity.googleapis.com/groups.discussion_forum": "", "cloudidentity.googleapis.com/groups.security": ""}
	wantError := func(err error, code int) {
		t.Helper()
		var ae *googleapi.Error
		if !errors.As(err, &ae) || ae.Code != code {
			t.Fatalf("error=%v want status %d", err, code)
		}
		var body struct {
			Error struct {
				Status string `json:"status"`
			} `json:"error"`
		}
		if err := json.Unmarshal([]byte(ae.Body), &body); err != nil || body.Error.Status == "" {
			t.Fatalf("canonical error body: %s", ae.Body)
		}
	}
	_, err = identity.Groups.Patch(parentName, &cloudidentity.Group{Labels: labels}).UpdateMask("labels").Do()
	wantError(err, 400)
	before, err := identity.Groups.Get(parentName).Do()
	if err != nil || len(before.Labels) != 1 {
		t.Fatalf("failed conversion changed state: %#v %v", before, err)
	}
	if before.Parent != "customers/C-example.test" || before.CreateTime == "" || before.UpdateTime == "" {
		t.Fatalf("group metadata: %#v", before)
	}
	if _, err := identity.Groups.Patch(childName, &cloudidentity.Group{Labels: labels}).UpdateMask("labels").Do(); err != nil {
		t.Fatal(err)
	}
	if _, err := identity.Groups.Patch(parentName, &cloudidentity.Group{Labels: labels}).UpdateMask("labels").Do(); err != nil {
		t.Fatal(err)
	}
	_, err = identity.Groups.Patch(parentName, &cloudidentity.Group{Labels: map[string]string{"cloudidentity.googleapis.com/groups.discussion_forum": ""}}).UpdateMask("labels").Do()
	wantError(err, 400)
	third, err := dir.Groups.Insert(&directory.Group{Email: "regular@example.test", Name: "Regular"}).Do()
	if err != nil {
		t.Fatal(err)
	}
	_, err = dir.Members.Insert(parent.Id, &directory.Member{Email: third.Email, Type: "GROUP"}).Do()
	wantErrorCode(t, err, 400)
	for _, test := range []struct {
		name, mask string
		body       *cloudidentity.Group
		code       int
	}{
		{"missing mask", "", &cloudidentity.Group{Labels: labels}, 400},
		{"unknown mask", "groupKey", &cloudidentity.Group{Labels: labels}, 400},
		{"missing labels", "labels", &cloudidentity.Group{}, 400},
		{"nonempty label", "labels", &cloudidentity.Group{Labels: map[string]string{"cloudidentity.googleapis.com/groups.discussion_forum": "invalid"}}, 400},
		{"unmodeled valid label", "labels", &cloudidentity.Group{Labels: map[string]string{"cloudidentity.googleapis.com/groups.discussion_forum": "", "cloudidentity.googleapis.com/groups.locked": ""}}, 501},
	} {
		t.Run(test.name, func(t *testing.T) {
			_, err := identity.Groups.Patch(parentName, test.body).UpdateMask(test.mask).Do()
			wantError(err, test.code)
		})
	}
	if _, err := identity.Groups.Patch(parentName, &cloudidentity.Group{Description: strings.Repeat("x", 4097)}).UpdateMask("description").Do(); err != nil {
		t.Fatal(err)
	}
	longRead, err := identity.Groups.Get(parentName).Do()
	if err != nil || len(longRead.Description) != 4097 {
		t.Fatalf("long description readback: %#v %v", longRead, err)
	}
	if _, err := identity.Groups.Patch(parentName, &cloudidentity.Group{DisplayName: "Renamed", Description: "Updated"}).UpdateMask("display_name,description").Do(); err != nil {
		t.Fatal(err)
	}
	read, err := dir.Groups.Get(parent.Id).Do()
	if err != nil || read.Name != "Renamed" || read.Description != "Updated" {
		t.Fatalf("Directory identity readback: %#v %v", read, err)
	}
	if _, err := identity.Groups.Patch(parentName, &cloudidentity.Group{}).UpdateMask("description").Do(); err != nil {
		t.Fatal(err)
	}
	readCI, err := identity.Groups.Get(parentName).Do()
	if err != nil || readCI.Description != "" || len(readCI.Labels) != 2 {
		t.Fatalf("mask clearing: %#v %v", readCI, err)
	}
	_, err = identity.Groups.Lookup().GroupKeyId(parent.Id).Do()
	wantError(err, 400)
	_, err = identity.Groups.Lookup().GroupKeyId(parent.Email).GroupKeyNamespace("identitysources/local").Do()
	wantError(err, 501)
}

func wantErrorCode(t *testing.T, err error, code int) {
	t.Helper()
	var ae *googleapi.Error
	if !errors.As(err, &ae) || ae.Code != code {
		t.Fatalf("error=%v want status %d", err, code)
	}
}
