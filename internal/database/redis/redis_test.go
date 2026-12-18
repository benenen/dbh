package redis

import (
	"context"
	"slices"
	"strings"
	"testing"

	goredis "github.com/redis/go-redis/v9"
)

func TestNormalizeRedisScheme(t *testing.T) {
	cases := []struct {
		in   string
		want string
	}{
		{"valkey://User:Pass@localhost:6379/0", "redis://User:Pass@localhost:6379/0"},
		{"VALKEYS://localhost:6379/1", "rediss://localhost:6379/1"},
		{"valkey+cluster://10.0.0.1:6379,10.0.0.2", "redis+cluster://10.0.0.1:6379,10.0.0.2"},
		{"valkeys+cluster://10.0.0.1:6379?insecure=true", "rediss+cluster://10.0.0.1:6379?insecure=true"},
		{"valkey+sentinel://10.0.0.1?master_name=mymaster", "redis+sentinel://10.0.0.1?master_name=mymaster"},
		{"valkeys+sentinel://10.0.0.1:26379/2", "rediss+sentinel://10.0.0.1:26379/2"},
		{"dragonfly://localhost:6379", "redis://localhost:6379"},
		{"keydb://localhost:6379", "redis://localhost:6379"},
		{"garnet://localhost:6379", "redis://localhost:6379"},
		{"redis://localhost:6379/0", "redis://localhost:6379/0"},
	}
	for _, tc := range cases {
		if got := normalizeRedisScheme(tc.in); got != tc.want {
			t.Errorf("normalizeRedisScheme(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
}

func TestClusterAndSentinelParsing(t *testing.T) {
	c, handled, err := parseClusterOrSentinel("redis+cluster://user%40a:p%40ss%3A1@10.0.0.1, [::1], [::1]:7000", -1, nil)
	if !handled || err != nil || c.mode != "cluster" {
		t.Fatalf("cluster parse = (handled=%v, err=%v, c=%+v)", handled, err, c)
	}
	cc := c.client.(*goredis.ClusterClient)
	opts := cc.Options()
	if opts.Username != "user@a" || opts.Password != "p@ss:1" {
		t.Fatalf("unescaped credentials = (%q, %q)", opts.Username, opts.Password)
	}
	wantAddrs := []string{"10.0.0.1:6379", "[::1]:6379", "[::1]:7000"}
	if !slices.Equal(opts.Addrs, wantAddrs) {
		t.Fatalf("cluster addrs = %v, want %v", opts.Addrs, wantAddrs)
	}
	_ = c.Close()

	ctls, handled, err := parseClusterOrSentinel("rediss+cluster://10.0.0.1?insecure=true", -1, nil)
	if !handled || err != nil {
		t.Fatalf("rediss+cluster err = %v", err)
	}
	if tlsCfg := ctls.client.(*goredis.ClusterClient).Options().TLSConfig; tlsCfg == nil || !tlsCfg.InsecureSkipVerify {
		t.Fatalf("expected InsecureSkipVerify=true, got %+v", tlsCfg)
	}
	_ = ctls.Close()

	if _, handled, err := parseClusterOrSentinel("redis+cluster://10.0.0.1", 1, nil); !handled || err == nil || !strings.Contains(err.Error(), "database 0") {
		t.Fatalf("cluster db=1 err = (%v, %v)", handled, err)
	}
	if _, handled, err := parseClusterOrSentinel("redis+cluster://,/", 0, nil); !handled || err == nil || !strings.Contains(err.Error(), "missing host") {
		t.Fatalf("cluster missing host err = (%v, %v)", handled, err)
	}

	s, handled, err := parseClusterOrSentinel("rediss+sentinel://app:sec@[::1],10.0.0.2/3?master_name=prod-master&sentinel_username=su&sentinel_password=sp&insecure=1", -1, nil)
	if !handled || err != nil || s.mode != "sentinel" || s.db != 3 {
		t.Fatalf("sentinel parse = (handled=%v, err=%v, c=%+v)", handled, err, s)
	}
	_ = s.Close()

	sOverride, handled, err := parseClusterOrSentinel("redis+sentinel://10.0.0.1/3?master_name=m", 5, nil)
	if !handled || err != nil || sOverride.db != 5 {
		t.Fatalf("sentinel override parse = (handled=%v, err=%v, c=%+v)", handled, err, sOverride)
	}
	_ = sOverride.Close()

	_, handled, _ = parseClusterOrSentinel("redis://localhost:6379/0", 0, nil)
	if handled {
		t.Fatal("standalone redis:// should not be handled by cluster/sentinel parser")
	}
}

func TestClusterDatabasesReturnsZero(t *testing.T) {
	c, handled, err := parseClusterOrSentinel("redis+cluster://127.0.0.1:6379", -1, nil)
	if !handled || err != nil {
		t.Fatalf("parseClusterOrSentinel: %v", err)
	}
	defer func() { _ = c.Close() }()

	dbs, err := (Driver{}).Databases(context.Background(), c)
	if err != nil {
		t.Fatalf("Databases: %v", err)
	}
	if !slices.Equal(dbs, []string{"0"}) {
		t.Fatalf("Databases = %v, want [0]", dbs)
	}
}
