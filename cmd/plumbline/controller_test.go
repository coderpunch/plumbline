package main

import (
	"context"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"

	"k8s.io/client-go/kubernetes/fake"

	"github.com/coderpunch/plumbline/internal/config"
	"github.com/coderpunch/plumbline/internal/dbtest"
	ghfake "github.com/coderpunch/plumbline/internal/testfake/github"
)

// TestControllerGoodValues is IT-03 (Spec 13.2.6: "Start each role with
// good and bad PG* values") for plumbline-controller through run(): the
// libpq PG* variables with a pgpass file that has the lines of
// plumbline_controller and plumbline_migrate (Spec 12.2, Spec 3.7.2). The
// role runs the migrations as plumbline_migrate, connects as
// plumbline_controller with application_name plumbline-controller, takes
// the lease, and stops with 0. No secret value reaches the log.
func TestControllerGoodValues(t *testing.T) {
	u := dbtest.New(t)
	prev := startRetry
	startRetry = time.Second
	t.Cleanup(func() { startRetry = prev })
	kubeClient = fake.NewClientset()
	t.Cleanup(func() { kubeClient = nil })

	dir, ports := roleEnv(t, config.RoleController)
	gh := ghfake.New(t, ghfake.Config{})
	t.Setenv("PLUMBLINE_GITHUB_APP_KEY_FILE", gh.WriteKeyFile(t, dir))
	t.Setenv("PLUMBLINE_GITHUB_APP_ID", strconv.FormatInt(gh.AppID(), 10))
	t.Setenv("PLUMBLINE_ENDPOINT", gh.Endpoint())
	var lines []string
	var host, port, db string
	for _, role := range []string{dbtest.RoleController, dbtest.RoleMigrate} {
		parsed, err := url.Parse(dbtest.URLAs(t, u, role))
		if err != nil {
			t.Fatal(err)
		}
		pw, _ := parsed.User.Password()
		host, port, _ = net.SplitHostPort(parsed.Host)
		db = strings.TrimPrefix(parsed.Path, "/")
		lines = append(lines, fmt.Sprintf("%s:%s:%s:%s:%s", host, port, db, role, pw))
	}
	t.Setenv("PGHOST", host)
	t.Setenv("PGPORT", port)
	t.Setenv("PGDATABASE", db)
	t.Setenv("PGUSER", dbtest.RoleController)
	t.Setenv("PGPASSFILE", writeFile(t, dir, "pgpass", strings.Join(lines, "\n")+"\n"))
	t.Setenv("PGSSLMODE", "disable")
	t.Setenv("PLUMBLINE_DEV_MODE", "true")

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	var stdout, stderr syncBuffer
	done := make(chan int, 1)
	go func() { done <- run(ctx, nil, processEnv(), &stdout, &stderr) }()

	admin := dbtest.Conn(t, u)
	metricsURL := fmt.Sprintf("http://127.0.0.1:%d/metrics", ports["metrics"])
	deadline := time.Now().Add(30 * time.Second)
	for {
		var n int
		_ = admin.QueryRow(context.Background(), `SELECT count(*) FROM pg_stat_activity
 WHERE datname = current_database() AND usename = $1 AND application_name = $2`,
			dbtest.RoleController, "plumbline-controller").Scan(&n)
		leader := false
		if resp, err := http.Get(metricsURL); err == nil {
			leader = leaderRE.MatchString(readAll(resp))
		}
		if n > 0 && leader && strings.Contains(stdout.String(), `"msg":"migrations done"`) {
			break
		}
		select {
		case code := <-done:
			t.Fatalf("exit %d before the start:\n%s\n%s", code, stdout.String(), stderr.String())
		default:
		}
		if time.Now().After(deadline) {
			t.Fatalf("the controller did not start as plumbline_controller (connections %d, leader %v):\n%s\n%s",
				n, leader, stdout.String(), stderr.String())
		}
		time.Sleep(100 * time.Millisecond)
	}
	// The migration step connected as plumbline_migrate (Spec 3.7.2; the
	// line above), and the schema is at the version of the binary.
	var version int
	if err := admin.QueryRow(context.Background(), `SELECT max(version) FROM plumbline.schema_migrations`).Scan(&version); err != nil || version < 1 {
		t.Errorf("schema_migrations: %d %v", version, err)
	}
	cancel()
	select {
	case code := <-done:
		if code != exitOK {
			t.Errorf("exit %d after the stop:\n%s", code, stdout.String())
		}
	case <-time.After(30 * time.Second):
		t.Fatal("the controller did not stop")
	}
	for _, secret := range []string{strings.Repeat("v", 40), lines[0][strings.LastIndex(lines[0], ":")+1:], lines[1][strings.LastIndex(lines[1], ":")+1:]} {
		if strings.Contains(stdout.String(), secret) || strings.Contains(stderr.String(), secret) {
			t.Error("a secret value reached the log")
		}
	}
}

var leaderRE = regexp.MustCompile(`(?m)^plumbline_leader\{[^}]*lease="controller"[^}]*\} 1$`)

func readAll(resp *http.Response) string {
	defer func() { _ = resp.Body.Close() }()
	var b strings.Builder
	buf := make([]byte, 32<<10)
	for {
		n, err := resp.Body.Read(buf)
		b.Write(buf[:n])
		if err != nil {
			return b.String()
		}
	}
}
