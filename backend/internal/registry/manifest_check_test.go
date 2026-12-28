package registry

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
)

func TestParseImageReference(t *testing.T) {
	cases := []struct {
		in       string
		scheme   string
		wantHost string
		wantRepo string
		wantRef  string
		wantErr  bool
	}{
		{
			in:       "harbor.example.com:8443/team/order-service:v1.4.2",
			wantHost: "harbor.example.com:8443",
			wantRepo: "team/order-service",
			wantRef:  "v1.4.2",
		},
		{
			in:       "swr.cn-north-4.myhuaweicloud.com/org/sub/app:v1@sha256:0123456789abcdef",
			wantHost: "swr.cn-north-4.myhuaweicloud.com",
			wantRepo: "org/sub/app",
			wantRef:  "sha256:0123456789abcdef",
		},
		{
			in:       "nginx:1.27-alpine",
			wantHost: "registry-1.docker.io",
			wantRepo: "library/nginx",
			wantRef:  "1.27-alpine",
		},
		{
			in:       "myorg/myapp",
			wantHost: "registry-1.docker.io",
			wantRepo: "myorg/myapp",
			wantRef:  "latest",
		},
		{
			in:       "http://127.0.0.1:5000/team/demo:v1",
			scheme:   "http",
			wantHost: "127.0.0.1:5000",
			wantRepo: "team/demo",
			wantRef:  "v1",
		},
		{in: "", wantErr: true},
		{in: "harbor.example.com/team/../evil:v1", wantErr: true},
		{in: "harbor.example.com/team/app:v1 extra", wantErr: true},
		{in: "harbor.example.com/team/app@md5:1234", wantErr: true},
	}

	for _, tc := range cases {
		scheme, host, repo, ref, err := ParseImageReference(tc.in)
		if tc.wantErr {
			if err == nil {
				t.Errorf("ParseImageReference(%q) 期望报错但成功", tc.in)
			}
			continue
		}
		if err != nil {
			t.Errorf("ParseImageReference(%q) 意外报错: %v", tc.in, err)
			continue
		}
		if scheme != tc.scheme || host != tc.wantHost || repo != tc.wantRepo || ref != tc.wantRef {
			t.Errorf("ParseImageReference(%q) = (%q, %q, %q, %q), want (%q, %q, %q, %q)",
				tc.in, scheme, host, repo, ref, tc.scheme, tc.wantHost, tc.wantRepo, tc.wantRef)
		}
	}
}

func TestCheckImageManifestHarborBearerAndNotFound(t *testing.T) {
	var srv *httptest.Server
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/service/token":
			u, p, ok := r.BasicAuth()
			if !ok || u != "harbor-user" || p != "harbor-pass" {
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
			if r.URL.Query().Get("service") != "harbor-registry" || r.URL.Query().Get("scope") != "repository:mall/order-service:pull" {
				t.Errorf("unexpected token query: %s", r.URL.RawQuery)
			}
			_, _ = w.Write([]byte(`{"token":"harbor-jwt-123"}`))
		case strings.HasPrefix(r.URL.Path, "/v2/mall/order-service/manifests/"):
			if r.Method != http.MethodHead {
				t.Errorf("expected HEAD method, got %s", r.Method)
			}
			accept := r.Header.Get("Accept")
			for _, mediaType := range []string{
				"application/vnd.docker.distribution.manifest.v2+json",
				"application/vnd.docker.distribution.manifest.list.v2+json",
				"application/vnd.oci.image.manifest.v1+json",
				"application/vnd.oci.image.index.v1+json",
			} {
				if !strings.Contains(accept, mediaType) {
					t.Errorf("Accept 头缺少 %s: %s", mediaType, accept)
				}
			}
			if r.Header.Get("Authorization") != "Bearer harbor-jwt-123" {
				w.Header().Set("Www-Authenticate", fmt.Sprintf(`Bearer realm="%s/service/token",service="harbor-registry",scope="repository:mall/order-service:pull"`, srv.URL))
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
			tag := strings.TrimPrefix(r.URL.Path, "/v2/mall/order-service/manifests/")
			if tag == "v1.4.2" {
				w.Header().Set("Docker-Content-Digest", "sha256:9f86d081884c7d659a2feaa0c55ad015a3bf4f1b2b0b822cd15d6c15b0f00a08")
				w.WriteHeader(http.StatusOK)
				return
			}
			w.WriteHeader(http.StatusNotFound)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	u, _ := url.Parse(srv.URL)
	cred := CredentialParams{
		Type:        CredentialTypeHarbor,
		RegistryURL: srv.URL,
		Username:    "harbor-user",
		Secret:      "harbor-pass",
	}

	exists, digest, err := CheckImageManifest(context.Background(), u.Host+"/mall/order-service:v1.4.2", cred)
	if err != nil || !exists || digest != "sha256:9f86d081884c7d659a2feaa0c55ad015a3bf4f1b2b0b822cd15d6c15b0f00a08" {
		t.Fatalf("存在镜像预检结果不符: exists=%v digest=%q err=%v", exists, digest, err)
	}

	exists, digest, err = CheckImageManifest(context.Background(), u.Host+"/mall/order-service:v9.9.9-missing", cred)
	if err != nil || exists || digest != "" {
		t.Fatalf("不存在 Tag 应返回 (false, \"\", nil)，实际: exists=%v digest=%q err=%v", exists, digest, err)
	}

	badCred := cred
	badCred.Secret = "wrong"
	exists, _, err = CheckImageManifest(context.Background(), u.Host+"/mall/order-service:v1.4.2", badCred)
	if !errors.Is(err, ErrUnauthorized) || exists {
		t.Fatalf("错误凭证应返回 ErrUnauthorized，实际: exists=%v err=%v", exists, err)
	}
}

func TestCheckImageManifestBasicAndSWRDerivedAuth(t *testing.T) {
	wantUser, wantPass := SWRDockerLoginCredential("cn-north-4", "SWR-AK", "SWR-SK")

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/swr/auth/v2/registry/auth":
			u, p, ok := r.BasicAuth()
			if !ok || u != wantUser || p != wantPass {
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
			_, _ = w.Write([]byte(`{"access_token":"swr-tok-777"}`))
		case "/v2/prod-ns/payment/manifests/v2.0.0":
			if r.Header.Get("Authorization") != "Bearer swr-tok-777" {
				// 测试相对路径 realm 解析
				w.Header().Set("Www-Authenticate", `Bearer realm="/swr/auth/v2/registry/auth",service="dockyard"`)
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
			w.Header().Set("Docker-Content-Digest", "sha256:swrdigest200")
			w.WriteHeader(http.StatusOK)
		case "/v2/basic-ns/app/manifests/v1.0.0":
			u, p, ok := r.BasicAuth()
			if !ok || u != "basic-u" || p != "basic-p" {
				w.Header().Set("Www-Authenticate", `Basic realm="Registry Realm"`)
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
			w.Header().Set("Docker-Content-Digest", "sha256:basicdigest100")
			w.WriteHeader(http.StatusOK)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	u, _ := url.Parse(srv.URL)
	swrCred := CredentialParams{
		Type:        CredentialTypeHuaweiCloudSWR,
		RegistryURL: srv.URL,
		Region:      "cn-north-4",
		Username:    "SWR-AK",
		Secret:      "SWR-SK",
	}
	exists, digest, err := CheckImageManifest(context.Background(), u.Host+"/prod-ns/payment:v2.0.0", swrCred)
	if err != nil || !exists || digest != "sha256:swrdigest200" {
		t.Fatalf("SWR HEAD Manifest 预检失败: exists=%v digest=%q err=%v", exists, digest, err)
	}

	basicCred := CredentialParams{
		Type:        CredentialTypeHarbor,
		RegistryURL: srv.URL,
		Username:    "basic-u",
		Secret:      "basic-p",
	}
	exists, digest, err = CheckImageManifest(context.Background(), u.Host+"/basic-ns/app:v1.0.0", basicCred)
	if err != nil || !exists || digest != "sha256:basicdigest100" {
		t.Fatalf("Basic HEAD Manifest 预检失败: exists=%v digest=%q err=%v", exists, digest, err)
	}
}

func TestCheckImageManifestBlocksSSRFMetadataRealm(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Www-Authenticate", `Bearer realm="http://169.254.169.254/latest/meta-data",service="evil"`)
		w.WriteHeader(http.StatusUnauthorized)
	}))
	defer srv.Close()

	u, _ := url.Parse(srv.URL)
	_, _, err := CheckImageManifest(context.Background(), u.Host+"/team/app:v1", CredentialParams{
		Type:        CredentialTypeHarbor,
		RegistryURL: srv.URL,
	})
	if err == nil {
		t.Fatal("指向云元数据地址的恶意 Bearer realm 必须被 SSRF 防线拦截")
	}
}
