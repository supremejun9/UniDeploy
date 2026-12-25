package native

import (
	"slices"
	"strings"
	"testing"
)

func TestBuildJobSpecDaemonModeUnprivilegedAndBuildctlAddr(t *testing.T) {
	in := validBuildInput()
	in.BuildkitMode = BuildkitModeDaemon
	in.BuildkitDaemonAddr = "tcp://buildkitd.unideploy-builds.svc.cluster.local:1234"
	in.ContextDir = "services/api"
	in.BaseImage = "golang:1.22"

	job, err := BuildJobSpec(in)
	if err != nil {
		t.Fatalf("daemon mode BuildJobSpec failed: %v", err)
	}

	if len(job.Spec.Template.Spec.Containers) != 1 {
		t.Fatalf("expected 1 container, got %d", len(job.Spec.Template.Spec.Containers))
	}
	main := job.Spec.Template.Spec.Containers[0]

	// 1. SecurityContext must be strictly unprivileged
	sc := main.SecurityContext
	if sc == nil {
		t.Fatal("daemon mode build container must set SecurityContext")
	}
	if sc.Privileged == nil || *sc.Privileged {
		t.Fatalf("daemon mode build container must set Privileged=false, got %+v", sc.Privileged)
	}
	if sc.AllowPrivilegeEscalation == nil || *sc.AllowPrivilegeEscalation {
		t.Fatalf("daemon mode build container must set AllowPrivilegeEscalation=false, got %+v", sc.AllowPrivilegeEscalation)
	}
	if sc.RunAsNonRoot == nil || !*sc.RunAsNonRoot {
		t.Fatalf("daemon mode build container must set RunAsNonRoot=true, got %+v", sc.RunAsNonRoot)
	}
	if sc.RunAsUser == nil || *sc.RunAsUser != nonRootBuildUID {
		t.Fatalf("daemon mode RunAsUser = %v, want %d", sc.RunAsUser, nonRootBuildUID)
	}
	if sc.Capabilities == nil || !slices.Contains(sc.Capabilities.Drop, "ALL") {
		t.Fatalf("daemon mode should drop ALL capabilities, got %+v", sc.Capabilities)
	}

	// 2. Command & Args must directly invoke buildctl --addr <addr> build ...
	if !slices.Equal(main.Command, []string{"buildctl"}) {
		t.Fatalf("daemon mode Command = %v, want [buildctl]", main.Command)
	}
	wantPrefix := []string{
		"--addr",
		"tcp://buildkitd.unideploy-builds.svc.cluster.local:1234",
		"build",
		"--frontend=dockerfile.v0",
		"--local=context=/workspace/services/api",
		"--local=dockerfile=/workspace",
	}
	if len(main.Args) < len(wantPrefix) || !slices.Equal(main.Args[:len(wantPrefix)], wantPrefix) {
		t.Fatalf("daemon mode Args prefix = %v, want %v", main.Args, wantPrefix)
	}

	// 3. Build args, cache args, and image push output must stay intact
	for _, want := range []string{
		"--opt=build-arg:A=1",
		"--opt=build-arg:B=2",
		"--opt=build-arg:BUILD_BASE_IMAGE=golang:1.22",
		"--export-cache=type=registry,ref=harbor.example.com/proj/app:buildcache,mode=max",
		"--import-cache=type=registry,ref=harbor.example.com/proj/app:buildcache",
		"--output=type=image,name=harbor.example.com/proj/app:v1.0.0,push=true",
	} {
		if !slices.Contains(main.Args, want) {
			t.Errorf("daemon mode Args missing %q; got %v", want, main.Args)
		}
	}

	// 4. Docker config auth mount & DOCKER_CONFIG env must remain intact, while local buildkit-cache emptyDir is omitted
	env := envMap(main.Env)
	if env["DOCKER_CONFIG"] != "/home/user/.docker" {
		t.Errorf("daemon mode DOCKER_CONFIG = %q, want /home/user/.docker", env["DOCKER_CONFIG"])
	}
	mounts := mountsOf(main.VolumeMounts)
	if mounts[dockerConfigMountPath] != dockerConfigVolume {
		t.Errorf("daemon mode missing docker config mount at %s", dockerConfigMountPath)
	}
	if _, hasLocalCache := mounts[buildkitCachePath]; hasLocalCache {
		t.Errorf("daemon mode should not mount emptyDir cache at %s", buildkitCachePath)
	}
	for _, v := range job.Spec.Template.Spec.Volumes {
		if v.Name == cacheVolumeName {
			t.Errorf("daemon mode should not declare %s emptyDir volume", cacheVolumeName)
		}
	}
}

func TestBuildJobSpecLegacyJobModeCompatibilityAndValidation(t *testing.T) {
	// Explicit "job" mode and empty mode must stay identical (legacy daemonless privileged mode)
	for _, mode := range []string{"", BuildkitModeJob, "JOB"} {
		in := validBuildInput()
		in.BuildkitMode = mode
		in.BuildkitDaemonAddr = "tcp://ignored.when.job:1234"

		job, err := BuildJobSpec(in)
		if err != nil {
			t.Fatalf("mode %q failed: %v", mode, err)
		}
		main := job.Spec.Template.Spec.Containers[0]
		if main.SecurityContext == nil || main.SecurityContext.Privileged == nil || !*main.SecurityContext.Privileged {
			t.Errorf("mode %q should remain privileged legacy mode", mode)
		}
		if len(main.Command) != 4 || main.Command[3] != "buildctl-daemonless.sh" {
			t.Errorf("mode %q Command = %v, want buildctl-daemonless.sh wrapper", mode, main.Command)
		}
		if len(main.Args) == 0 || main.Args[0] != "build" {
			t.Errorf("mode %q Args should start with 'build', got %v", mode, main.Args)
		}
	}

	// Daemon mode with empty address safely falls back to legacy job mode
	fallback := validBuildInput()
	fallback.BuildkitMode = BuildkitModeDaemon
	fallback.BuildkitDaemonAddr = ""
	job, err := BuildJobSpec(fallback)
	if err != nil {
		t.Fatalf("daemon mode without addr should fall back cleanly, got error: %v", err)
	}
	if main := job.Spec.Template.Spec.Containers[0]; len(main.Command) != 4 || main.Command[3] != "buildctl-daemonless.sh" {
		t.Errorf("expected fallback to buildctl-daemonless.sh, got %v", main.Command)
	}

	// Invalid BuildkitMode rejected
	badMode := validBuildInput()
	badMode.BuildkitMode = "docker"
	if _, err := BuildJobSpec(badMode); err == nil || !strings.Contains(err.Error(), "BuildkitMode") {
		t.Fatalf("expected invalid BuildkitMode error, got %v", err)
	}

	// Whitespace/quotes in BuildkitDaemonAddr rejected
	badAddr := validBuildInput()
	badAddr.BuildkitMode = BuildkitModeDaemon
	badAddr.BuildkitDaemonAddr = "tcp://buildkitd:1234;rm -rf /"
	// Note: spaces rejected
	if _, err := BuildJobSpec(badAddr); err == nil || !strings.Contains(err.Error(), "BuildkitDaemonAddr") {
		t.Fatalf("expected invalid BuildkitDaemonAddr error, got %v", err)
	}
}
