package main

import (
	"errors"
	"fmt"
	"net/url"
	"strings"
)

// Target guard. The import writes straight into `warehouses`, so by default it
// only runs against a throwaway local database. The shared database needs an
// explicit three-flag opt-in (see guardOpts). Nothing here ever puts the URI
// (or any part of it) into an error or log line.

// localHosts are the host names treated as "this machine".
var localHosts = map[string]bool{
	"localhost": true, "127.0.0.1": true, "::1": true, "host.docker.internal": true,
}

// dbNameMarkers: the database name must say it is disposable.
var dbNameMarkers = []string{"test", "seed", "local", "dev"}

// sharedDBNames are the values.yaml defaults (production / integration);
// importing into them is refused unless every shared-DB opt-in flag is given.
var sharedDBNames = map[string]bool{"crunchdb": true}

// guardOpts are the command-line overrides. A shared database needs all
// three: AllowShared, ConfirmDB equal to the database name (exact, case
// sensitive) and AllowRemote.
type guardOpts struct {
	AllowRemote bool
	AllowShared bool
	ConfirmDB   string
}

type target struct {
	dbName string
	local  bool
	shared bool
}

// checkTarget validates the import target before any connection is made.
func checkTarget(uri, dbName, environment string, opt guardOpts) (target, error) {
	if strings.TrimSpace(uri) == "" {
		return target{}, errors.New("MONGO_URI is not set (in .env or the environment)")
	}
	if strings.EqualFold(strings.TrimSpace(environment), "production") {
		return target{}, errors.New("ENVIRONMENT is production: refusing to import")
	}
	dbName = strings.TrimSpace(dbName)
	if dbName == "" {
		return target{}, errors.New("MONGO_DB_NAME must be set explicitly (the values.yaml fallback is the shared crunchDB)")
	}
	lower := strings.ToLower(dbName)
	if strings.Contains(lower, "prod") {
		return target{}, fmt.Errorf("database %q looks like production: refusing to import", dbName)
	}
	if opt.ConfirmDB != "" && opt.ConfirmDB != dbName {
		return target{}, fmt.Errorf("--confirm-db does not match MONGO_DB_NAME %q exactly", dbName)
	}
	shared := sharedDBNames[lower]
	if shared {
		var missing []string
		if !opt.AllowShared {
			missing = append(missing, "--allow-shared-db")
		}
		if opt.ConfirmDB == "" {
			missing = append(missing, "--confirm-db="+dbName)
		}
		if !opt.AllowRemote {
			missing = append(missing, "--allow-remote-host")
		}
		if len(missing) > 0 {
			return target{}, fmt.Errorf("database %q is the shared default database: refusing to import without %s",
				dbName, strings.Join(missing, " "))
		}
	} else {
		if opt.AllowShared {
			return target{}, fmt.Errorf("--allow-shared-db is only for the shared database, not %q", dbName)
		}
		marked := false
		for _, m := range dbNameMarkers {
			if strings.Contains(lower, m) {
				marked = true
				break
			}
		}
		if !marked {
			return target{}, fmt.Errorf("database %q must contain one of %s", dbName, strings.Join(dbNameMarkers, ", "))
		}
	}
	hosts, srv, err := uriHosts(uri)
	if err != nil {
		return target{}, err
	}
	local := !srv
	for _, h := range hosts {
		if !localHosts[h] {
			local = false
		}
	}
	if !local && !opt.AllowRemote {
		return target{}, errors.New("MONGO_URI does not point at this machine (localhost / 127.0.0.1); pass --allow-remote-host to override")
	}
	return target{dbName: dbName, local: local, shared: shared}, nil
}

// uriHosts returns the lower-cased host names of a mongodb:// or
// mongodb+srv:// URI (credentials, ports, path and options stripped).
func uriHosts(uri string) (hosts []string, srv bool, err error) {
	rest, ok := strings.CutPrefix(strings.TrimSpace(uri), "mongodb://")
	if !ok {
		if rest, ok = strings.CutPrefix(strings.TrimSpace(uri), "mongodb+srv://"); !ok {
			return nil, false, errors.New("MONGO_URI must start with mongodb:// or mongodb+srv://")
		}
		srv = true
	}
	if i := strings.IndexAny(rest, "/?"); i >= 0 {
		rest = rest[:i]
	}
	if i := strings.LastIndex(rest, "@"); i >= 0 {
		rest = rest[i+1:]
	}
	for _, h := range strings.Split(rest, ",") {
		host := strings.TrimSpace(h)
		if strings.HasPrefix(host, "[") {
			if j := strings.Index(host, "]"); j > 0 {
				host = host[1:j]
			}
		} else if j := strings.LastIndex(host, ":"); j >= 0 {
			host = host[:j]
		}
		host = strings.ToLower(host)
		if host == "" {
			return nil, srv, errors.New("MONGO_URI has an empty host")
		}
		hosts = append(hosts, host)
	}
	return hosts, srv, nil
}

// redact strips the URI and its credentials from a driver error message.
func redact(err error, uri string) string {
	msg := err.Error()
	if uri == "" {
		return msg
	}
	msg = strings.ReplaceAll(msg, uri, "<MONGO_URI>")
	// url.Parse rejects multi-host URIs, so cut the userinfo by hand.
	_, rest, _ := strings.Cut(uri, "://")
	if i := strings.IndexAny(rest, "/?"); i >= 0 {
		rest = rest[:i]
	}
	if i := strings.LastIndex(rest, "@"); i >= 0 {
		name, pw, _ := strings.Cut(rest[:i], ":")
		for _, s := range []string{pw, name} {
			if s == "" {
				continue
			}
			msg = strings.ReplaceAll(msg, s, "<redacted>")
			if dec, err := url.PathUnescape(s); err == nil && dec != s {
				msg = strings.ReplaceAll(msg, dec, "<redacted>")
			}
		}
	}
	return msg
}
