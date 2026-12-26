package k8s

import (
	"context"
	"testing"

	"github.com/goatkit/goatflow/internal/platform/services/registry"
)

func TestWave2DetectEnvironmentKnativeAndLocal(t *testing.T) {
	t.Setenv("K_SERVICE", "my-svc")
	if got := detectEnvironment(); got != EnvKnative {
		t.Fatalf("K_SERVICE env=%v", got)
	}
	t.Setenv("K_SERVICE", "")
	// Host has no /.dockerenv and no k8s/openshift secret dirs in CI/test env.
	got := detectEnvironment()
	if got != EnvLocal && got != EnvDocker && got != EnvKubernetes && got != EnvOpenShift {
		t.Fatalf("unexpected env %v", got)
	}
	d := NewDetector()
	if d.Environment() != got {
		t.Fatalf("NewDetector env=%v detect=%v", d.Environment(), got)
	}
	if d.IsKubernetes() != (got == EnvKubernetes || got == EnvKnative || got == EnvOpenShift) {
		t.Fatalf("IsKubernetes mismatch for %v", got)
	}
}

func TestWave2NewDetectorNamespaceDefaults(t *testing.T) {
	t.Setenv("POD_NAMESPACE", "")
	t.Setenv("CLUSTER_NAME", "")
	d := NewDetector()
	if d.namespace != "default" {
		t.Fatalf("namespace=%q", d.namespace)
	}
	t.Setenv("POD_NAMESPACE", "prod")
	t.Setenv("CLUSTER_NAME", "c1")
	d = NewDetector()
	if d.namespace != "prod" || d.cluster != "c1" {
		t.Fatalf("ns=%q cluster=%q", d.namespace, d.cluster)
	}
}

func TestWave2AdaptServiceConfigNonKubernetesPassthrough(t *testing.T) {
	d := &Detector{environment: EnvLocal, namespace: "default"}
	cfg := &registry.ServiceConfig{ID: "x", Host: "db"}
	if got := d.AdaptServiceConfig(cfg); got != cfg {
		t.Fatal("non-k8s adaptation must return the same config pointer")
	}
}

func TestWave2AdaptServiceConfigKubernetes(t *testing.T) {
	d := &Detector{environment: EnvKubernetes, namespace: "prod"}
	cfg := &registry.ServiceConfig{ID: "db", Host: "postgres", Port: 5432}
	adapted := d.AdaptServiceConfig(cfg)
	if adapted.Host != "postgres.prod.svc.cluster.local" {
		t.Fatalf("host=%q", adapted.Host)
	}
	if adapted.Labels["kubernetes.io/namespace"] != "prod" ||
		adapted.Labels["kubernetes.io/environment"] != "kubernetes" {
		t.Fatalf("labels=%v", adapted.Labels)
	}
	// Dotted hosts are already FQDNs.
	dotted := d.AdaptServiceConfig(&registry.ServiceConfig{ID: "db", Host: "postgres.other.svc"})
	if dotted.Host != "postgres.other.svc" {
		t.Fatalf("dotted host rewritten: %q", dotted.Host)
	}
	// Empty host untouched.
	if got := d.AdaptServiceConfig(&registry.ServiceConfig{ID: "db"}); got.Host != "" {
		t.Fatalf("empty host: %q", got.Host)
	}
	// Original config not mutated (shallow copy).
	if cfg.Host != "postgres" || cfg.Labels != nil {
		t.Fatalf("input mutated: %+v", cfg)
	}
}

func TestWave2AdaptServiceConfigKnativeCaps(t *testing.T) {
	t.Setenv("K_SERVICE", "svc")
	t.Setenv("K_REVISION", "r7")
	d := &Detector{environment: EnvKnative, namespace: "ns"}
	cfg := &registry.ServiceConfig{ID: "cache", Host: "valkey", MaxConns: 50, MinConns: 9}
	adapted := d.AdaptServiceConfig(cfg)
	if adapted.MaxConns != 5 || adapted.MinConns != 1 {
		t.Fatalf("pool caps %d/%d", adapted.MaxConns, adapted.MinConns)
	}
	if adapted.Options["service_discovery"] != "knative" {
		t.Fatalf("options=%v", adapted.Options)
	}
	if adapted.Annotations["serving.knative.dev/service"] != "svc" ||
		adapted.Annotations["serving.knative.dev/revision"] != "r7" {
		t.Fatalf("annotations=%v", adapted.Annotations)
	}
	// Small pools left alone.
	small := d.AdaptServiceConfig(&registry.ServiceConfig{ID: "c", MaxConns: 3, MinConns: 0})
	if small.MaxConns != 3 || small.MinConns != 0 {
		t.Fatalf("small pools capped: %d/%d", small.MaxConns, small.MinConns)
	}
}

func TestWave2LoadFromSecretsAbsentFilesNoop(t *testing.T) {
	d := &Detector{environment: EnvKubernetes}
	cfg := &registry.ServiceConfig{ID: "definitely-not-a-real-id-xyz", Username: "u", Password: "p", Host: "h"}
	d.loadFromSecrets(cfg)
	if cfg.Username != "u" || cfg.Password != "p" || cfg.Host != "h" {
		t.Fatalf("absent secret files must not clobber config: %+v", cfg)
	}
}

func TestWave2DiscoverServices(t *testing.T) {
	local := &Detector{environment: EnvLocal}
	if _, err := local.DiscoverServices(context.Background(), registry.ServiceTypeDatabase); err == nil {
		t.Fatal("local discovery accepted")
	}
	d := &Detector{environment: EnvKubernetes}
	t.Setenv("POSTGRES_SERVICE_HOST", "")
	t.Setenv("VALKEY_SERVICE_HOST", "")
	if got, err := d.DiscoverServices(context.Background(), registry.ServiceTypeDatabase); err != nil || len(got) != 0 {
		t.Fatalf("empty discovery got=%v err=%v", got, err)
	}
	t.Setenv("POSTGRES_SERVICE_HOST", "pg")
	t.Setenv("POSTGRES_SERVICE_PORT", "")
	t.Setenv("VALKEY_SERVICE_HOST", "vk")
	t.Setenv("VALKEY_SERVICE_PORT", "notaport")
	got, err := d.DiscoverServices(context.Background(), registry.ServiceTypeDatabase)
	if err != nil || len(got) != 2 {
		t.Fatalf("discovery got=%v err=%v", got, err)
	}
	if got[0].Port != 5432 || got[0].Provider != registry.ProviderPostgres || got[0].Host != "pg" {
		t.Fatalf("postgres entry %+v", got[0])
	}
	if got[1].Port != 0 || got[1].Provider != registry.ProviderValkey {
		t.Fatalf("valkey entry %+v", got[1])
	}
}

func TestWave2WatchServices(t *testing.T) {
	if err := (&Detector{environment: EnvLocal}).WatchServices(context.Background(), nil); err == nil {
		t.Fatal("local watch accepted")
	}
	if err := (&Detector{environment: EnvKubernetes}).WatchServices(context.Background(), nil); err == nil {
		t.Fatal("k8s watch should be not-implemented")
	}
}

func TestWave2Atoi(t *testing.T) {
	for in, want := range map[string]int{"5432": 5432, " 6379 ": 6379, "": 0, "abc": 0, "-1": -1} {
		if got := atoi(in); got != want {
			t.Fatalf("atoi(%q)=%d want %d", in, got, want)
		}
	}
}
