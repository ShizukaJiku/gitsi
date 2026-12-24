package devstack

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
)

func (e Engine) buildInputHash(build *Build, hashes map[string]string) (string, error) {
	inputs := build.projectInputs()
	key := strings.Join(inputs, "\x00")
	if digest, ok := hashes[key]; ok {
		return digest, nil
	}
	digest, err := hashInputs(e.Source, inputs)
	if err == nil {
		hashes[key] = digest
	}
	return digest, err
}

func (e Engine) imageID(ctx context.Context, image string) string {
	if id := e.images[image]; id != "" {
		return id
	}
	out, err := e.Run(ctx, e.Source, nil, nil, append(e.docker(), "image", "inspect", "--format", "{{.Id}}", image)...)
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(out))
}

func (e Engine) buildReason(ctx context.Context, s *State, name, image, key string, checkOnly bool) string {
	recordedKey, recordedID, _ := strings.Cut(s.Builds[name], ":")
	switch {
	case recordedKey == "":
		return "no recorded build"
	case recordedKey != key:
		return "build inputs changed"
	case recordedID == "":
		return "no recorded image identity"
	}
	id := e.imageID(ctx, image)
	switch {
	case id == "":
		return "image missing or unavailable"
	case id != recordedID:
		// A rollback may have restored the previous deployment's tag. The new build is
		// still valid if Docker can address its original image ID.
		if !checkOnly && id == s.restoredTags[image] && e.imageID(ctx, recordedID) == recordedID {
			if _, err := e.Run(ctx, e.Source, nil, nil, append(e.docker(), "image", "tag", recordedID, image)...); err == nil {
				return ""
			}
		}
		return "image identity changed"
	default:
		return ""
	}
}

func (e Engine) recordBuild(s *State, name, image, key, id string) error {
	if id == "" {
		return fmt.Errorf("%s: build did not produce %s", name, image)
	}
	if s.Builds == nil {
		s.Builds = map[string]string{}
	}
	s.Builds[name] = key + ":" + id
	// The tag has one image: the last one built is the one they all run. Not so between committed and edited code: an edited build is
	// not taken for the commit of another component, nor the other way round.
	tree := s.BuildParts[name]["worktree"]
	for other, c := range e.Manifest.Components {
		recorded, _, ok := strings.Cut(s.Builds[other], ":")
		if ok && e.Manifest.Components[name].Build != nil && c.Build != nil && c.Image == image && s.BuildParts[other]["worktree"] == tree {
			s.Builds[other] = recorded + ":" + id
		}
	}
	delete(s.restoredTags, image)
	delete(s.Brought, name)
	return e.save(s)
}

// composeBuildIdentity fingerprints the rendered build section and local context.
// Unsupported contexts (including service dependencies and external secrets) fall back to Compose.
func (e Engine) composeBuildIdentity(ctx context.Context, c Component, models map[string]composeModel) (image, key string) {
	model, loaded := models[c.Group]
	if !loaded {
		out, err := e.compose(ctx, c, "config", "--format", "json")
		if err == nil {
			_ = json.Unmarshal(out, &model)
		}
		models[c.Group] = model
	}
	service := model.Services[c.Service]
	var options map[string]json.RawMessage
	if json.Unmarshal(service.Build, &options) != nil {
		return "", ""
	}
	// Options that reference external inputs need their own input discovery.
	for option := range options {
		switch option {
		case "context", "dockerfile", "dockerfile_inline", "args", "target", "labels", "platforms",
			"network", "extra_hosts", "isolation", "shm_size", "ulimits", "privileged",
			"no_cache", "pull", "tags":
		default:
			return "", ""
		}
	}
	if string(options["no_cache"]) == "true" || string(options["pull"]) == "true" || len(options["tags"]) != 0 {
		return "", ""
	}
	var dir, dockerfile string
	if json.Unmarshal(options["context"], &dir) != nil || !filepath.IsAbs(dir) {
		return "", ""
	}
	digest, err := hashInputs(dir, []string{"."})
	if err != nil {
		return "", ""
	}
	delete(options, "context")
	var dockerfileHash string
	if len(options["dockerfile_inline"]) == 0 {
		if raw := options["dockerfile"]; len(raw) != 0 && json.Unmarshal(raw, &dockerfile) != nil {
			return "", ""
		}
		if dockerfile == "" {
			dockerfile = "Dockerfile"
		}
		if !filepath.IsAbs(dockerfile) {
			dockerfile = filepath.Join(dir, dockerfile)
		}
		inputs := []string{filepath.Base(dockerfile)}
		if _, err := os.Stat(dockerfile + ".dockerignore"); !os.IsNotExist(err) {
			inputs = append(inputs, filepath.Base(dockerfile)+".dockerignore")
		}
		dockerfileHash, err = hashInputs(filepath.Dir(dockerfile), inputs)
		if err != nil {
			return "", ""
		}
		delete(options, "dockerfile")
	}
	image = service.Image
	if image == "" {
		image = e.composeProject(c.Group) + "-" + c.Service
	}
	return image, fingerprint([]any{"compose-v1", image, service.Platform, options, digest, dockerfileHash, e.buildToolInputs(&Build{Docker: &DockerImage{}})})
}

func (e Engine) buildToolInputs(b *Build) map[string]string {
	env := e.runtimeEnv()
	value := func(name string) string {
		if val, ok := env[name]; ok {
			return val
		}
		return os.Getenv(name)
	}
	inputs := map[string]string{}
	if b.Docker != nil || b.Maven != nil {
		for _, name := range []string{"DOCKER_DEFAULT_PLATFORM", "BUILDX_BUILDER", "DOCKER_HOST", "DOCKER_CONTEXT"} {
			inputs[name] = value(name)
		}
		inputs["docker_context"] = e.DockerContext
	}
	if b.Maven != nil {
		for _, name := range []string{"JAVA_HOME", "JDK_" + b.Maven.Java, "PATH", "MAVEN_HOME", "M2_HOME", "MAVEN_ARGS", "MAVEN_OPTS", "JAVA_TOOL_OPTIONS", "JDK_JAVA_OPTIONS"} {
			inputs[name] = value(name)
		}
		jdk := resolveJDK(b.Maven.Java, env)
		if jdk == "" {
			jdk = value("JAVA_HOME")
		}
		trackFile := func(name, path string) {
			if raw, err := os.ReadFile(path); err == nil {
				inputs[name] = fingerprint(raw)
			}
		}
		if jdk != "" {
			trackFile("jdk_release", filepath.Join(jdk, "release"))
		}
		if maven, err := exec.LookPath("mvn"); err == nil {
			trackFile("maven_launcher", maven)
			home := filepath.Dir(filepath.Dir(maven))
			if libs, err := filepath.Glob(filepath.Join(home, "lib", "maven-core-*.jar")); err == nil {
				inputs["maven_core"] = strings.Join(libs, "|")
			}
			trackFile("maven_global_settings", filepath.Join(home, "conf", "settings.xml"))
		}
		if home, err := os.UserHomeDir(); err == nil {
			trackFile("maven_user_settings", filepath.Join(home, ".m2", "settings.xml"))
		}
	}
	for _, name := range b.Env {
		inputs[name] = value(name)
	}
	return inputs
}
