/*
 * (c) Copyright IBM Corp. 2026
 */

package e2e

import (
	"bytes"
	"context"
	"encoding/xml"
	"slices"
	"strings"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/util/wait"
	"sigs.k8s.io/e2e-framework/klient/k8s/resources"
	"sigs.k8s.io/e2e-framework/pkg/envconf"
	"sigs.k8s.io/e2e-framework/pkg/features"

	"github.com/instana/instana-agent-operator/pkg/k8s/object/builders/common/constants"
)

func TestExternalSecretMounts(t *testing.T) {
	for _, tc := range []struct {
		name        string
		downloadKey string
	}{
		{name: "distinct download key", downloadKey: "e2e-download"},
		{name: "agent key only"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			CollectOperatorLogsOnFailure(t)
			agent := NewAgentCr()
			data := map[string]string{"key": agent.Spec.Agent.Key}
			if tc.downloadKey != "" {
				data["downloadKey"] = tc.downloadKey
			}
			agent.Spec.Agent.Key = ""
			agent.Spec.Agent.KeysSecret = envconf.RandomName("external-keys", 24)

			feature := features.New(tc.name).
				Setup(SetupOperatorDevBuild()).
				Setup(createExternalKeys(agent.Spec.Agent.KeysSecret, data)).
				Setup(DeployAgentCr(&agent)).
				Assess("wait for agent", WaitForAgentDaemonSetToBecomeReady()).
				Assess("check secrets volume", ValidateSecretFilesMounted()).
				Assess("check sensitive environment variables", ValidateSensitiveEnvVarsNotSet()).
				Assess("check mounted keys and Maven passwords", checkExternalFiles(constants.ComponentInstanaAgent, data)).
				Feature()
			testEnv.Test(t, feature)
		})
	}
}

func TestRemoteExternalSecretMounts(t *testing.T) {
	CollectOperatorLogsOnFailure(t)
	agent := NewAgentRemoteCr(AgentRemoteCustomResourceName)
	data := map[string]string{
		"key":                       agent.Spec.Agent.Key,
		"downloadKey":               "e2e-download",
		"proxyUser":                 "proxy-user",
		"proxyPassword":             "proxy-pass",
		"httpsProxy":                "http://127.0.0.1:3128",
		"mirrorReleaseRepoUsername": "release-user",
		"mirrorReleaseRepoPassword": "release-pass",
		"mirrorSharedRepoUsername":  "shared-user",
		"mirrorSharedRepoPassword":  "shared-pass",
	}
	agent.Spec.Agent.Key = ""
	agent.Spec.Agent.KeysSecret = envconf.RandomName("external-keys", 24)
	feature := features.New("remote agent credentials supplied only by an external Secret").
		Setup(SetupOperatorDevBuild()).
		Setup(createExternalKeys(agent.Spec.Agent.KeysSecret, data)).
		Setup(DeployAgentRemoteCr(&agent)).
		Assess("wait for remote agent", WaitForDeploymentToBecomeReady(AgentRemoteDeploymentName+agent.Name)).
		Assess("check secrets volume", ValidateRemoteSecretFilesMounted()).
		Assess("check sensitive environment variables", ValidateRemoteSensitiveEnvVarsNotSet()).
		Assess("check all mounted credentials", checkExternalFiles(constants.ComponentInstanaAgentRemote, data)).
		Feature()
	testEnv.Test(t, feature)
}

func createExternalKeys(name string, data map[string]string) features.Func {
	return func(ctx context.Context, t *testing.T, cfg *envconf.Config) context.Context {
		secret := &corev1.Secret{
			ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: cfg.Namespace()},
			StringData: data,
		}
		if err := cfg.Client().Resources(cfg.Namespace()).Create(ctx, secret); err != nil {
			t.Fatal(err)
		}
		CleanupSecretAfterTest(t, cfg.Namespace(), name)
		return ctx
	}
}

func checkExternalFiles(component string, data map[string]string) features.Func {
	return func(ctx context.Context, t *testing.T, cfg *envconf.Config) context.Context {
		r := cfg.Client().Resources(cfg.Namespace())
		pods := &corev1.PodList{}
		selector := resources.WithLabelSelector("app.kubernetes.io/component=" + component)
		if err := r.List(ctx, pods, selector); err != nil {
			t.Fatal(err)
		}
		var pod *corev1.Pod
		for i := range pods.Items {
			candidate := &pods.Items[i]
			if candidate.DeletionTimestamp == nil && candidate.Status.Phase == corev1.PodRunning &&
				(component != constants.ComponentInstanaAgent || hasDaemonSetOwner(candidate)) {
				pod = candidate
				break
			}
		}
		if pod == nil {
			t.Fatalf("no running %s pod found", component)
		}
		container := firstContainerOrFail(t, pod)
		// Keep credentials out of exec arguments, test failures and CI logs.
		exec := func(ctx context.Context, command ...string) ([]byte, error) {
			var stdout, stderr bytes.Buffer
			err := r.ExecInPod(
				ctx,
				pod.Namespace,
				pod.Name,
				container.Name,
				command,
				&stdout,
				&stderr,
			)
			return stdout.Bytes(), err
		}
		listing, err := exec(ctx, "ls", "-1", constants.InstanaSecretsDirectory)
		if err != nil {
			t.Fatalf("cannot list mounted credentials: %v", err)
		}
		files := strings.Fields(string(listing))
		for key, path := range map[string]string{
			"key":                       constants.SecretFileAgentKey,
			"downloadKey":               constants.SecretFileDownloadKey,
			"proxyUser":                 constants.SecretFileProxyUser,
			"proxyPassword":             constants.SecretFileProxyPassword,
			"httpsProxy":                constants.SecretFileHttpsProxy,
			"mirrorReleaseRepoUsername": constants.SecretFileMirrorReleaseRepoUsername,
			"mirrorReleaseRepoPassword": constants.SecretFileMirrorReleaseRepoPassword,
			"mirrorSharedRepoUsername":  constants.SecretFileMirrorSharedRepoUsername,
			"mirrorSharedRepoPassword":  constants.SecretFileMirrorSharedRepoPassword,
		} {
			expected, present := data[key]
			if slices.Contains(files, path) != present {
				t.Fatalf("file %s should be mounted if and only if %s is present", path, key)
			}
			if !present {
				continue
			}
			actual, err := exec(ctx, "cat", constants.InstanaSecretsDirectory+"/"+path)
			if err != nil || string(actual) != expected {
				t.Fatalf("missing or incorrect mounted file %s (exec error: %v)", path, err)
			}
		}
		if component == constants.ComponentInstanaAgent {
			expected := data["downloadKey"]
			if expected == "" {
				expected = data["key"]
			}
			// Pod readiness can precede the entrypoint rendering mvn-settings.xml.
			err := wait.PollUntilContextTimeout(
				ctx,
				2*time.Second,
				time.Minute,
				true,
				func(ctx context.Context) (bool, error) {
					raw, err := exec(ctx, "cat", "/opt/instana/agent/etc/mvn-settings.xml")
					return err == nil && mavenPasswordsMatch(raw, expected), nil
				},
			)
			if err != nil {
				t.Fatalf(
					"shared and features Maven passwords did not match the expected key: %v",
					err,
				)
			}
		}
		return ctx
	}
}

func mavenPasswordsMatch(raw []byte, expected string) bool {
	var settings struct {
		Servers []struct {
			ID       string `xml:"id"`
			Password string `xml:"password"`
		} `xml:"servers>server"`
	}
	if xml.Unmarshal(raw, &settings) != nil {
		return false
	}
	found := map[string]bool{}
	for _, server := range settings.Servers {
		if server.ID == "shared" || server.ID == "features" {
			if server.Password != expected {
				return false
			}
			found[server.ID] = true
		}
	}
	return found["shared"] && found["features"]
}
