package server_test

import (
	"crypto/x509"
	"encoding/json"
	"net/http"
	"net/url"
	"os"
	"testing"

	directory "google.golang.org/api/admin/directory/v1"
)

type dwdContainerState struct {
	PrivateKey []byte
	Bearer     string
	GroupID    string
}

func TestDWDStandaloneContainer(t *testing.T) {
	stage := os.Getenv("FLOCI_GWS_DWD_TEST_STAGE")
	if stage == "" {
		t.Skip("run with scripts/dwd-e2e")
	}
	d := dwdServer{
		t: t, base: os.Getenv("FLOCI_GWS_DWD_TEST_ENDPOINT"), control: os.Getenv("FLOCI_GWS_DWD_TEST_CONTROL"),
		audience: os.Getenv("FLOCI_GWS_DWD_TEST_AUDIENCE"),
	}
	endpoint, err := url.Parse(d.base)
	if err != nil || endpoint.Scheme != "http" || endpoint.Hostname() != "127.0.0.1" ||
		endpoint.Port() == "" || endpoint.User != nil || endpoint.Path != "" || endpoint.RawQuery != "" {
		t.Fatal("DWD container test requires a loopback endpoint")
	}
	stateFile := os.Getenv("FLOCI_GWS_DWD_TEST_STATE")
	switch stage {
	case "seed":
		key := newDWDKey(t)
		d.seedAdmin()
		d.write(http.MethodPut, dwdGrantPath, d.control, grantFor(t, key), http.StatusOK)
		token := d.token(key, dwdAdminEmail, directory.AdminDirectoryGroupScope)
		group, err := d.directory(token).Groups.Insert(&directory.Group{Email: dwdGroupEmail, Name: "Container DWD"}).Do()
		if err != nil {
			t.Fatal(err)
		}
		raw, err := json.Marshal(dwdContainerState{
			PrivateKey: x509.MarshalPKCS1PrivateKey(key), Bearer: token, GroupID: group.Id,
		})
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(stateFile, raw, 0600); err != nil {
			t.Fatal(err)
		}
	case "restart":
		raw, err := os.ReadFile(stateFile)
		if err != nil {
			t.Fatal(err)
		}
		var state dwdContainerState
		if err := json.Unmarshal(raw, &state); err != nil {
			t.Fatal(err)
		}
		key, err := x509.ParsePKCS1PrivateKey(state.PrivateKey)
		if err != nil {
			t.Fatal(err)
		}
		_, err = d.directory(state.Bearer).Groups.Get(state.GroupID).Do()
		checkDWDStatus(t, err, http.StatusUnauthorized)
		d.write(http.MethodGet, dwdGrantPath, d.control, nil, http.StatusOK)
		token := d.token(key, dwdAdminEmail, directory.AdminDirectoryGroupReadonlyScope)
		group, err := d.directory(token).Groups.Get(state.GroupID).Do()
		if err != nil || group.Email != dwdGroupEmail {
			t.Fatalf("restart readback: %+v (%v)", group, err)
		}
		d.write(http.MethodDelete, dwdGrantPath, d.control, nil, http.StatusNoContent)
		_, err = d.directory(token).Groups.Get(state.GroupID).Do()
		checkDWDStatus(t, err, http.StatusUnauthorized)
	default:
		t.Fatalf("unknown DWD container test stage %q", stage)
	}
}
