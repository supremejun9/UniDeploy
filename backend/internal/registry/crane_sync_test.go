package registry

import (
	"context"
	"encoding/base64"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/google/go-containerregistry/pkg/authn"
	"github.com/google/go-containerregistry/pkg/name"
	ociregistry "github.com/google/go-containerregistry/pkg/registry"
	"github.com/google/go-containerregistry/pkg/v1/random"
	"github.com/google/go-containerregistry/pkg/v1/remote"
	"github.com/unideploy/unideploy/internal/model"
)

func newAuthRegistryHandler(t *testing.T, wantUser, wantPass string, writeCount *atomic.Int32) http.Handler {
	t.Helper()
	base := ociregistry.New()
	expected := "Basic " + base64.StdEncoding.EncodeToString([]byte(wantUser+":"+wantPass))
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != expected {
			w.Header().Set("Www-Authenticate", `Basic realm="test-registry"`)
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = w.Write([]byte(`{"errors":[{"code":"UNAUTHORIZED","message":"authentication required"}]}`))
			return
		}
		if writeCount != nil && (r.Method == http.MethodPut || r.Method == http.MethodPost || r.Method == http.MethodPatch) {
			writeCount.Add(1)
		}
		base.ServeHTTP(w, r)
	})
}

func seedRandomImage(t *testing.T, serverHost, repoTag, user, pass string) string {
	t.Helper()
	img, err := random.Image(2048, 2)
	if err != nil {
		t.Fatalf("random.Image failed: %v", err)
	}
	ref, err := name.ParseReference(serverHost+"/"+repoTag, name.Insecure)
	if err != nil {
		t.Fatalf("ParseReference failed: %v", err)
	}
	if err := remote.Write(ref, img, remote.WithAuth(&authn.Basic{Username: user, Password: pass})); err != nil {
		t.Fatalf("remote.Write failed: %v", err)
	}
	d, err := img.Digest()
	if err != nil {
		t.Fatalf("img.Digest failed: %v", err)
	}
	return d.String()
}

func TestSyncImageAcrossRegistries_HarborToSWR_AndIdempotent(t *testing.T) {
	prevAllow := AllowPrivateEndpoints()
	SetAllowPrivateEndpoints(true)
	t.Cleanup(func() { SetAllowPrivateEndpoints(prevAllow) })

	const (
		harborUser = "harbor-admin"
		harborPass = "HarborPass123!"
		swrRegion  = "cn-north-4"
		swrAK      = "TESTACCESSKEY001"
		swrSK      = "TestSecretKey001"
	)
	swrDerivedUser, swrDerivedPass := SWRDockerLoginCredential(swrRegion, swrAK, swrSK)

	srcSrv := httptest.NewServer(newAuthRegistryHandler(t, harborUser, harborPass, nil))
	defer srcSrv.Close()

	var dstWrites atomic.Int32
	dstSrv := httptest.NewServer(newAuthRegistryHandler(t, swrDerivedUser, swrDerivedPass, &dstWrites))
	defer dstSrv.Close()

	srcHost := strings.TrimPrefix(srcSrv.URL, "http://")
	dstHost := strings.TrimPrefix(dstSrv.URL, "http://")

	wantDigest := seedRandomImage(t, srcHost, "uat/order-service:v2.1.0", harborUser, harborPass)

	req := SyncImageRequest{
		SourceRef: srcHost + "/uat/order-service:v2.1.0",
		TargetRef: dstHost + "/prod-org/order-service:v2.1.0",
		SourceCred: CredentialParams{
			Type:        model.CredentialTypeHarbor,
			RegistryURL: srcSrv.URL,
			Username:    harborUser,
			Secret:      harborPass,
		},
		TargetCred: CredentialParams{
			Type:        model.CredentialTypeHuaweiCloudSWR,
			RegistryURL: dstSrv.URL,
			Region:      swrRegion,
			Username:    swrAK,
			Secret:      swrSK,
		},
	}

	// 1. 首次跨仓流式同步成功且 SourceDigest == TargetDigest
	res, err := SyncImageAcrossRegistries(context.Background(), req)
	if err != nil {
		t.Fatalf("first SyncImageAcrossRegistries failed: %v", err)
	}
	if !res.Copied || res.Skipped {
		t.Fatalf("want Copied=true Skipped=false, got %+v", res)
	}
	if res.SourceDigest != wantDigest || res.TargetDigest != wantDigest {
		t.Fatalf("digest mismatch: want %s, got source=%s target=%s", wantDigest, res.SourceDigest, res.TargetDigest)
	}
	writesAfterCopy := dstWrites.Load()
	if writesAfterCopy == 0 {
		t.Fatal("expected write requests to target registry during initial sync")
	}

	// 2. 重复调用幂等命中 Skipped=true 且不再向目标仓写入
	res2, err := SyncImageAcrossRegistries(context.Background(), req)
	if err != nil {
		t.Fatalf("second SyncImageAcrossRegistries failed: %v", err)
	}
	if res2.Copied || !res2.Skipped {
		t.Fatalf("want Copied=false Skipped=true, got %+v", res2)
	}
	if res2.SourceDigest != wantDigest || res2.TargetDigest != wantDigest {
		t.Fatalf("idempotent digest mismatch: %+v", res2)
	}
	if dstWrites.Load() != writesAfterCopy {
		t.Fatalf("expected no target writes on idempotent skip, before=%d after=%d", writesAfterCopy, dstWrites.Load())
	}
}

func TestSyncImageAcrossRegistries_MultiArchIndex(t *testing.T) {
	prevAllow := AllowPrivateEndpoints()
	SetAllowPrivateEndpoints(true)
	t.Cleanup(func() { SetAllowPrivateEndpoints(prevAllow) })

	srcSrv := httptest.NewServer(ociregistry.New())
	defer srcSrv.Close()
	dstSrv := httptest.NewServer(ociregistry.New())
	defer dstSrv.Close()

	srcHost := strings.TrimPrefix(srcSrv.URL, "http://")
	dstHost := strings.TrimPrefix(dstSrv.URL, "http://")

	idx, err := random.Index(1024, 1, 2)
	if err != nil {
		t.Fatalf("random.Index failed: %v", err)
	}
	srcRef, err := name.ParseReference(srcHost+"/team/multiarch:v1", name.Insecure)
	if err != nil {
		t.Fatalf("ParseReference failed: %v", err)
	}
	if err := remote.WriteIndex(srcRef, idx); err != nil {
		t.Fatalf("remote.WriteIndex failed: %v", err)
	}
	wantDigest, err := idx.Digest()
	if err != nil {
		t.Fatalf("idx.Digest failed: %v", err)
	}

	res, err := SyncImageAcrossRegistries(context.Background(), SyncImageRequest{
		SourceRef: srcHost + "/team/multiarch:v1",
		TargetRef: dstHost + "/prod/multiarch:v1",
	})
	if err != nil {
		t.Fatalf("multi-arch sync failed: %v", err)
	}
	if !res.Copied || res.SourceDigest != wantDigest.String() || res.TargetDigest != wantDigest.String() {
		t.Fatalf("unexpected multi-arch sync result: %+v, want digest=%s", res, wantDigest)
	}
}

func TestSyncImageAcrossRegistries_AuthErrors(t *testing.T) {
	prevAllow := AllowPrivateEndpoints()
	SetAllowPrivateEndpoints(true)
	t.Cleanup(func() { SetAllowPrivateEndpoints(prevAllow) })

	const (
		harborUser = "admin"
		harborPass = "correct-pass"
		swrRegion  = "cn-east-3"
		swrAK      = "AK001"
		swrSK      = "SK001"
	)
	swrUser, swrPass := SWRDockerLoginCredential(swrRegion, swrAK, swrSK)

	srcSrv := httptest.NewServer(newAuthRegistryHandler(t, harborUser, harborPass, nil))
	defer srcSrv.Close()
	dstSrv := httptest.NewServer(newAuthRegistryHandler(t, swrUser, swrPass, nil))
	defer dstSrv.Close()

	srcHost := strings.TrimPrefix(srcSrv.URL, "http://")
	dstHost := strings.TrimPrefix(dstSrv.URL, "http://")
	seedRandomImage(t, srcHost, "team/app:v1", harborUser, harborPass)

	t.Run("source wrong password", func(t *testing.T) {
		_, err := SyncImageAcrossRegistries(context.Background(), SyncImageRequest{
			SourceRef: srcHost + "/team/app:v1",
			TargetRef: dstHost + "/org/app:v1",
			SourceCred: CredentialParams{
				Type:        model.CredentialTypeHarbor,
				RegistryURL: srcSrv.URL,
				Username:    harborUser,
				Secret:      "wrong-password",
			},
			TargetCred: CredentialParams{
				Type:        model.CredentialTypeHuaweiCloudSWR,
				RegistryURL: dstSrv.URL,
				Region:      swrRegion,
				Username:    swrAK,
				Secret:      swrSK,
			},
		})
		if err == nil {
			t.Fatal("expected auth error for wrong source password")
		}
		if !errors.Is(err, ErrUnauthorized) {
			t.Fatalf("expected ErrUnauthorized, got: %v", err)
		}
	})

	t.Run("target wrong SWR secret", func(t *testing.T) {
		_, err := SyncImageAcrossRegistries(context.Background(), SyncImageRequest{
			SourceRef: srcHost + "/team/app:v1",
			TargetRef: dstHost + "/org/app:v1",
			SourceCred: CredentialParams{
				Type:        model.CredentialTypeHarbor,
				RegistryURL: srcSrv.URL,
				Username:    harborUser,
				Secret:      harborPass,
			},
			TargetCred: CredentialParams{
				Type:        model.CredentialTypeHuaweiCloudSWR,
				RegistryURL: dstSrv.URL,
				Region:      swrRegion,
				Username:    swrAK,
				Secret:      "wrong-swr-secret",
			},
		})
		if err == nil {
			t.Fatal("expected auth error for wrong target SWR secret")
		}
		if !errors.Is(err, ErrUnauthorized) {
			t.Fatalf("expected ErrUnauthorized, got: %v", err)
		}
	})
}

func TestSyncImageAcrossRegistries_SelfSignedTLSAndSSRFGuard(t *testing.T) {
	prevAllow := AllowPrivateEndpoints()
	SetAllowPrivateEndpoints(true)
	t.Cleanup(func() { SetAllowPrivateEndpoints(prevAllow) })

	srcSrv := httptest.NewTLSServer(ociregistry.New())
	defer srcSrv.Close()
	dstSrv := httptest.NewTLSServer(ociregistry.New())
	defer dstSrv.Close()

	srcHost := strings.TrimPrefix(srcSrv.URL, "https://")
	dstHost := strings.TrimPrefix(dstSrv.URL, "https://")

	img, err := random.Image(1024, 1)
	if err != nil {
		t.Fatalf("random.Image failed: %v", err)
	}
	srcRef, err := name.ParseReference(srcHost + "/tls/app:v1")
	if err != nil {
		t.Fatalf("ParseReference failed: %v", err)
	}
	if err := remote.Write(srcRef, img, remote.WithTransport(srcSrv.Client().Transport)); err != nil {
		t.Fatalf("remote.Write failed: %v", err)
	}

	res, err := SyncImageAcrossRegistries(context.Background(), SyncImageRequest{
		SourceRef:          srcHost + "/tls/app:v1",
		TargetRef:          dstHost + "/tls/app:v1",
		InsecureSkipVerify: true,
	})
	if err != nil {
		t.Fatalf("self-signed TLS sync failed: %v", err)
	}
	if !res.Copied || res.SourceDigest != res.TargetDigest {
		t.Fatalf("unexpected TLS sync result: %+v", res)
	}

	// SSRF guard: 关闭 AllowPrivateEndpoints 时必须拦截回环/私网地址
	SetAllowPrivateEndpoints(false)
	_, err = SyncImageAcrossRegistries(context.Background(), SyncImageRequest{
		SourceRef:          srcHost + "/tls/app:v1",
		TargetRef:          dstHost + "/tls/app:v1",
		InsecureSkipVerify: true,
	})
	if err == nil || !errors.Is(err, ErrRegistryConnectionFailed) {
		t.Fatalf("expected SSRF rejection with ErrRegistryConnectionFailed, got: %v", err)
	}
}
