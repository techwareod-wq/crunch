package main

import (
	"errors"
	"strings"
	"testing"
)

func TestCheckTarget(t *testing.T) {
	const local = "mongodb://127.0.0.1:27017"
	const atlas = "mongodb+srv://u:secret@cluster0.abc.mongodb.net/?retryWrites=true"
	remote := guardOpts{AllowRemote: true}
	shared := guardOpts{AllowRemote: true, AllowShared: true, ConfirmDB: "crunchDB"}
	cases := []struct {
		name, uri, db, env string
		opt                guardOpts
		wantErr            string // substring; "" = allowed
		wantLocal          bool
	}{
		{"local seed db", local, "crunch_local_seed", "", guardOpts{}, "", true},
		{"localhost with creds", "mongodb://u:p@localhost:27017/?authSource=admin", "crunch_test", "integration", guardOpts{}, "", true},
		{"ipv6 loopback", "mongodb://[::1]:27017", "seed_db", "", guardOpts{}, "", true},
		{"no uri", "", "crunch_test", "", guardOpts{}, "MONGO_URI is not set", false},
		{"no db name", local, "", "", guardOpts{}, "MONGO_DB_NAME must be set", false},
		{"prod in name", local, "crunch_prod_test", "", guardOpts{}, "looks like production", false},
		{"PROD upper", local, "PRODseed", "", guardOpts{}, "looks like production", false},
		{"shared default", local, "crunchDB", "", guardOpts{}, "shared default", false},
		{"unmarked name", local, "crunch", "", guardOpts{}, "must contain one of", false},
		{"production env", local, "crunch_test", "production", guardOpts{}, "ENVIRONMENT is production", false},
		{"remote host", "mongodb://db.example.com:27017", "crunch_test", "", guardOpts{}, "does not point at this machine", false},
		{"atlas srv", "mongodb+srv://u:secret@cluster0.abc.mongodb.net/", "crunch_test", "", guardOpts{}, "does not point at this machine", false},
		{"mixed hosts", "mongodb://127.0.0.1:27017,db2.example.com:27017", "crunch_test", "", guardOpts{}, "does not point at this machine", false},
		{"remote allowed", "mongodb+srv://cluster0.abc.mongodb.net/", "crunch_test", "", remote, "", false},
		{"remote allowed still blocks prod", "mongodb+srv://cluster0.abc.mongodb.net/", "prod_test", "", remote, "looks like production", false},
		// Shared crunchDB: all three opt-in flags or nothing.
		{"shared, all three flags", atlas, "crunchDB", "", shared, "", false},
		{"shared, all three flags, local host", local, "crunchDB", "", shared, "", true},
		{"shared, only remote", atlas, "crunchDB", "", remote, "--allow-shared-db --confirm-db=crunchDB", false},
		{"shared, no confirm", atlas, "crunchDB", "", guardOpts{AllowRemote: true, AllowShared: true}, "without --confirm-db=crunchDB", false},
		{"shared, no remote flag", atlas, "crunchDB", "", guardOpts{AllowShared: true, ConfirmDB: "crunchDB"}, "without --allow-remote-host", false},
		{"shared, no allow flag", atlas, "crunchDB", "", guardOpts{AllowRemote: true, ConfirmDB: "crunchDB"}, "without --allow-shared-db", false},
		{"shared, confirm wrong case", atlas, "crunchDB", "", guardOpts{AllowRemote: true, AllowShared: true, ConfirmDB: "crunchdb"}, "does not match", false},
		{"shared, confirm other db", atlas, "crunchDB", "", guardOpts{AllowRemote: true, AllowShared: true, ConfirmDB: "crunch_test"}, "does not match", false},
		{"shared, production env", atlas, "crunchDB", "production", shared, "ENVIRONMENT is production", false},
		{"allow-shared on a non-shared db", local, "crunch_test", "", guardOpts{AllowShared: true, ConfirmDB: "crunch_test"}, "only for the shared database", false},
		{"confirm mismatch on test db", local, "crunch_test", "", guardOpts{ConfirmDB: "crunchDB"}, "does not match", false},
		{"bad scheme", "postgres://localhost", "crunch_test", "", guardOpts{}, "must start with mongodb", false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got, err := checkTarget(c.uri, c.db, c.env, c.opt)
			if c.wantErr == "" {
				if err != nil {
					t.Fatalf("unexpected error: %v", err)
				}
				if got.local != c.wantLocal {
					t.Fatalf("local = %v, want %v", got.local, c.wantLocal)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), c.wantErr) {
				t.Fatalf("err = %v, want it to contain %q", err, c.wantErr)
			}
			if c.uri != "" && strings.Contains(err.Error(), c.uri) {
				t.Fatalf("error leaks the URI: %v", err)
			}
		})
	}
}

func TestRedact(t *testing.T) {
	uri := "mongodb+srv://admin:s3cr%40t@cluster0.abc.mongodb.net/crunch?retryWrites=true"
	err := errors.New("connection() error occurred during connection handshake: auth error: sasl conversation error: unable to authenticate using mechanism \"SCRAM-SHA-256\": (AuthenticationFailed) bad auth for admin with s3cr@t on " + uri)
	got := redact(err, uri)
	for _, leak := range []string{uri, "s3cr%40t", "s3cr@t", "admin"} {
		if strings.Contains(got, leak) {
			t.Fatalf("redacted message still contains %q: %s", leak, got)
		}
	}
}
