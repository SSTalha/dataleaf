package sqlsource

import (
	"context"
	"encoding/json"
	"errors"
	"github.com/SSTalha/dataleaf"
	"net"
	"net/url"
	"strings"
	"testing"
	"time"
)

func TestSelectStatementQuotesEveryIdentifier(t *testing.T) {
	for _, test := range []struct {
		postgres bool
		want     string
	}{
		{true, `SELECT "id", "a""b]c" FROM "schema"."table"`},
		{false, `SELECT [id], [a"b]]c] FROM [schema].[table]`},
	} {
		got, err := (reader{postgres: test.postgres}).selectStatement("schema.table", []string{"id", `a"b]c`})
		if err != nil || got != test.want {
			t.Fatalf("selectStatement = %q, %v, want %q", got, err, test.want)
		}
	}
	if _, err := (reader{}).selectStatement("unqualified", []string{"id"}); err == nil {
		t.Fatal("expected an error for an unqualified resource")
	}
}

func TestSQLServerConnectionURL(t *testing.T) {
	driver, dsn, err := (reader{}).connectionURL(map[string]string{
		"server": "tcp:sql.example.com,1444", "database": "ops&sales", "username": "read@ops", "password": "pass;word",
	})
	if err != nil || driver != "sqlserver" {
		t.Fatalf("driver=%s err=%v", driver, err)
	}
	address, err := url.Parse(dsn)
	if err != nil {
		t.Fatal(err)
	}
	params := address.Query()
	password, _ := address.User.Password()
	if address.Host != "sql.example.com:1444" || password != "pass;word" ||
		params.Get("encrypt") != "true" || params.Get("TrustServerCertificate") != "false" || params.Get("database") != "ops&sales" {
		t.Fatal("SQL Server connection settings were not encoded correctly")
	}
}

func TestNormalizeDriverValues(t *testing.T) {
	date := time.Date(2026, 1, 2, 0, 0, 0, 0, time.UTC)
	for _, test := range []struct {
		input any
		kind  string
		want  string
	}{
		{[]byte("9007199254740993.1234"), "DECIMAL", `"9007199254740993.1234"`},
		{[]byte(`{"id":9007199254740993}`), "JSONB", `{"id":9007199254740993}`},
		{date, "DATE", `"2026-01-02"`},
	} {
		got, err := normalize(test.input, test.kind)
		if err != nil {
			t.Fatal(err)
		}
		data, err := json.Marshal(got)
		if err != nil || string(data) != test.want {
			t.Fatalf("normalize(%s) = %s, %v, want %s", test.kind, data, err, test.want)
		}
	}
}

func TestSelectStatementRejectsInjectionAttempts(t *testing.T) {
	r := reader{postgres: true}
	got, err := r.selectStatement(`s.t"; DROP TABLE x;--`, []string{`id" FROM y;--`})
	want := `SELECT "id"" FROM y;--" FROM "s"."t""; DROP TABLE x;--"`
	if err != nil || got != want {
		t.Fatalf("got %q, %v", got, err)
	}
	for _, resource := range []string{"", ".t", "s.", "a\x00.b"} {
		if _, err := r.selectStatement(resource, []string{"id"}); !errors.Is(err, dataleaf.ErrInvalidRequest) {
			t.Fatalf("resource %q: %v", resource, err)
		}
	}
}

func TestVersionGate(t *testing.T) {
	for _, test := range []struct {
		edition, major int64
		ok             bool
	}{{3, 15, false}, {3, 16, true}, {5, 12, true}, {8, 0, true}} {
		if err := checkVersion(test.edition, test.major); (err == nil) != test.ok {
			t.Fatalf("edition %d major %d: %v", test.edition, test.major, err)
		}
	}
}

func TestReadRejectsModeAndCheckpoint(t *testing.T) {
	for _, req := range []dataleaf.Request{
		{Resource: "s.t", Fields: []string{"id"}, Options: map[string]string{"mode": "incremental"}},
		{Resource: "s.t", Fields: []string{"id"}, Checkpoint: map[string]any{"a": 1}},
	} {
		err := reader{}.Read(context.Background(), req, nil)
		if !errors.Is(err, dataleaf.ErrInvalidRequest) {
			t.Fatalf("expected invalid request, got %v", err)
		}
	}
}

func TestPostgresSSLMode(t *testing.T) {
	creds := map[string]string{"server": "db.example.com", "database": "d", "username": "u", "password": "p"}
	_, dsn, err := (reader{postgres: true}).connectionURL(creds)
	if err != nil || !strings.Contains(dsn, "sslmode=verify-full") {
		t.Fatalf("default sslmode: %s %v", dsn, err)
	}
	creds["sslmode"] = "require"
	if _, dsn, _ = (reader{postgres: true}).connectionURL(creds); !strings.Contains(dsn, "sslmode=require") {
		t.Fatalf("relaxed sslmode: %s", dsn)
	}
	creds["sslmode"] = "verify-full&host=evil"
	if _, _, err = (reader{postgres: true}).connectionURL(creds); !errors.Is(err, dataleaf.ErrInvalidRequest) {
		t.Fatalf("expected rejection, got %v", err)
	}
}

func TestSQLServerReadOnlyIntentAndHostParsing(t *testing.T) {
	_, dsn, err := (reader{}).connectionURL(map[string]string{"server": `tcp:h\inst,1433`, "database": "d", "username": "u", "password": "p"})
	if err != nil || !strings.Contains(dsn, "ApplicationIntent=ReadOnly") || !strings.Contains(dsn, "/inst") {
		t.Fatalf("dsn %s %v", dsn, err)
	}
	host, port, instance, err := parseSQLServerHost("[::1],1433", "")
	if err != nil || host != "::1" || port != "1433" || instance != "" {
		t.Fatalf("%q %q %q %v", host, port, instance, err)
	}
	if _, _, _, err := parseSQLServerHost("h,", ""); err == nil {
		t.Fatal("expected an empty port error")
	}
}

func TestAddressGuard(t *testing.T) {
	for address, blocked := range map[string]bool{
		"127.0.0.1:5432": true, "[::1]:5432": true, "169.254.169.254:80": true, "10.0.0.5:1433": true,
		"192.168.1.1:1": true, "172.16.0.1:1": true, "[::ffff:127.0.0.1]:1": true, "8.8.8.8:5432": false,
	} {
		if err := denyPrivateAddress("tcp", address, nil); (err != nil) != blocked {
			t.Fatalf("%s blocked=%v err=%v", address, blocked, err)
		}
	}
}

func TestDialerDeniesLoopbackUnlessAllowed(t *testing.T) {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	go func() {
		if c, err := listener.Accept(); err == nil {
			c.Close()
		}
	}()
	_, err = (reader{allowPrivate: false}).dialer().DialContext(context.Background(), "tcp", listener.Addr().String())
	if !errors.Is(err, errBlockedAddress) {
		t.Fatalf("expected blocked address, got %v", err)
	}
	conn, err := (reader{allowPrivate: true}).dialer().DialContext(context.Background(), "tcp", listener.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	conn.Close()
}

func TestAllowPrivateFromEnv(t *testing.T) {
	t.Setenv(allowPrivateEnv, "false")
	if allowPrivateFromEnv() {
		t.Fatal("expected deny")
	}
	t.Setenv(allowPrivateEnv, "")
	if !allowPrivateFromEnv() {
		t.Fatal("expected default allow")
	}
}
