/*
(c) Copyright IBM Corp. 2024, 2025
*/

package secrets

import (
	"testing"

	instanav1 "github.com/instana/instana-agent-operator/api/v1"
	"github.com/instana/instana-agent-operator/internal/mocks"
	backend "github.com/instana/instana-agent-operator/pkg/k8s/object/builders/common/backends"
	"github.com/instana/instana-agent-operator/pkg/pointer"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

func TestConfigBuilderComponentName(t *testing.T) {
	statusManager := &mocks.MockAgentStatusManager{}
	defer statusManager.AssertExpectations(t)
	s := NewConfigBuilder(&instanav1.InstanaAgent{}, statusManager, &corev1.Secret{}, make([]backend.K8SensorBackend, 0))

	assert.True(t, s.IsNamespaced())
}

func TestConfigBuilderIsNamespaced(t *testing.T) {
	statusManager := &mocks.MockAgentStatusManager{}
	defer statusManager.AssertExpectations(t)
	s := NewConfigBuilder(&instanav1.InstanaAgent{}, statusManager, &corev1.Secret{}, make([]backend.K8SensorBackend, 0))

	assert.Equal(t, "instana-agent", s.ComponentName())
}

// TestAgentSecretConfigBuild is a all-in-one test to go through the agent config to extract secrets in all cases
func TestAgentSecretConfigBuild(t *testing.T) {
	objectMeta := metav1.ObjectMeta{
		Name:      "object-name-value",
		Namespace: "object-namespace-value",
	}
	objectMetaConfig := metav1.ObjectMeta{
		Name:      objectMeta.Name + "-config",
		Namespace: objectMeta.Namespace,
	}
	cluster := instanav1.Name{
		Name: objectMeta.Name,
	}
	backends := []instanav1.BackendSpec{
		{
			EndpointHost: "additional-backend-2-host",
			EndpointPort: "additional-backend-2-port",
			Key:          "additional-backend-2-key",
		},
		{
			EndpointHost: "additional-backend-3-host",
			EndpointPort: "additional-backend-3-port",
			Key:          "additional-backend-3-key",
		},
		{
			EndpointHost: "additional-backend-4-host",
			EndpointPort: "additional-backend-4-port",
			Key:          "additional-backend-4-key",
		},
	}
	prometheus := instanav1.Prometheus{
		RemoteWrite: instanav1.Enabled{
			Enabled: pointer.To(true),
		},
	}
	otlp := instanav1.OpenTelemetry{
		Enabled: instanav1.Enabled{Enabled: pointer.To(false)},
	}
	secretType := metav1.TypeMeta{
		APIVersion: "v1",
		Kind:       "Secret",
	}

	for _, test := range []struct {
		name        string
		agent       instanav1.InstanaAgent
		k8sBackends []backend.K8SensorBackend
		keysSecret  *corev1.Secret
		expected    map[string][]byte
	}{
		{
			name: "Should return v1.Secret struct containing data from the InstanaAgentSpec as Backend-1.cfg with inline field, yaml and pure string fields",
			agent: instanav1.InstanaAgent{
				ObjectMeta: objectMeta,
				Spec: instanav1.InstanaAgentSpec{
					Cluster: cluster,
					Agent: instanav1.BaseAgentSpec{
						EndpointHost:      "main-backend-host",
						EndpointPort:      "main-backend-port",
						Key:               "main-backend-key",
						ConfigurationYaml: "configuration-yaml-value",
						ProxyHost:         "proxy-host-value",
						ProxyPort:         "proxy-port-value",
						ProxyUser:         "proxy-user-value",
						ProxyPassword:     "proxy-password-value",
						ProxyUseDNS:       true,
					},
					OpenTelemetry: otlp,
					Prometheus:    prometheus,
				},
			},
			k8sBackends: []backend.K8SensorBackend{
				{
					ResourceSuffix: "",
					EndpointHost:   "main-backend-host",
					EndpointPort:   "main-backend-port",
					EndpointKey:    "main-backend-key",
				},
			},
			keysSecret: &corev1.Secret{},
			expected: map[string][]byte{
				"cluster_name":       []byte(objectMeta.Name),
				"configuration.yaml": []byte("configuration-yaml-value"),
				"configuration-prometheus-remote-write.yaml":   []byte("com.instana.plugin.prometheus:\n    remote_write:\n        enabled: true\n"),
				"configuration-disable-kubernetes-sensor.yaml": []byte("com.instana.plugin.kubernetes:\n    enabled: false\n"),
				"configuration-opentelemetry.yaml":             []byte("com.instana.plugin.opentelemetry:\n    enabled: false\n"),
				"com.instana.agent.main.sender.Backend-1.cfg":  []byte("host=main-backend-host\nport=main-backend-port\nprotocol=HTTP/2\nkey=main-backend-key\nproxy.type=HTTP\nproxy.host=proxy-host-value\nproxy.port=proxy-port-value\nproxy.dns=true\nproxy.user=proxy-user-value\nproxy.password=proxy-password-value\n"),
			},
		},
		{
			name: "Should return v1.Secret struct containing Backend-2+ configs as Backend-1 configuration is missing",
			agent: instanav1.InstanaAgent{
				ObjectMeta: objectMeta,
				Spec: instanav1.InstanaAgentSpec{
					Agent: instanav1.BaseAgentSpec{
						ProxyHost:          "proxy-host-value",
						ProxyPort:          "proxy-port-value",
						ProxyUser:          "proxy-user-value",
						ProxyPassword:      "proxy-password-value",
						ProxyUseDNS:        true,
						AdditionalBackends: backends,
					},
					OpenTelemetry: otlp,
				},
			},
			k8sBackends: []backend.K8SensorBackend{
				{
					ResourceSuffix: "",
					EndpointHost:   "",
					EndpointPort:   "",
					EndpointKey:    "",
				},
				{
					ResourceSuffix: "-2",
					EndpointHost:   "additional-backend-2-host",
					EndpointPort:   "additional-backend-2-port",
					EndpointKey:    "additional-backend-2-key",
				},
				{
					ResourceSuffix: "-3",
					EndpointHost:   "additional-backend-3-host",
					EndpointPort:   "additional-backend-3-port",
					EndpointKey:    "additional-backend-3-key",
				},
				{
					ResourceSuffix: "-4",
					EndpointHost:   "additional-backend-4-host",
					EndpointPort:   "additional-backend-4-port",
					EndpointKey:    "additional-backend-4-key",
				},
			},
			keysSecret: &corev1.Secret{},
			expected: map[string][]byte{
				"configuration-disable-kubernetes-sensor.yaml": []byte("com.instana.plugin.kubernetes:\n    enabled: false\n"),
				"configuration-opentelemetry.yaml":             []byte("com.instana.plugin.opentelemetry:\n    enabled: false\n"),
				"com.instana.agent.main.sender.Backend-2.cfg":  []byte("host=additional-backend-2-host\nport=additional-backend-2-port\nprotocol=HTTP/2\nkey=additional-backend-2-key\nproxy.type=HTTP\nproxy.host=proxy-host-value\nproxy.port=proxy-port-value\nproxy.dns=true\nproxy.user=proxy-user-value\nproxy.password=proxy-password-value\n"),
				"com.instana.agent.main.sender.Backend-3.cfg":  []byte("host=additional-backend-3-host\nport=additional-backend-3-port\nprotocol=HTTP/2\nkey=additional-backend-3-key\nproxy.type=HTTP\nproxy.host=proxy-host-value\nproxy.port=proxy-port-value\nproxy.dns=true\nproxy.user=proxy-user-value\nproxy.password=proxy-password-value\n"),
				"com.instana.agent.main.sender.Backend-4.cfg":  []byte("host=additional-backend-4-host\nport=additional-backend-4-port\nprotocol=HTTP/2\nkey=additional-backend-4-key\nproxy.type=HTTP\nproxy.host=proxy-host-value\nproxy.port=proxy-port-value\nproxy.dns=true\nproxy.user=proxy-user-value\nproxy.password=proxy-password-value\n"),
			},
		},
		{
			name: "Should return corev1.Secret struct containing both Backend-1 and additional backends",
			agent: instanav1.InstanaAgent{
				ObjectMeta: objectMeta,
				Spec: instanav1.InstanaAgentSpec{
					Agent: instanav1.BaseAgentSpec{
						EndpointHost:       "main-backend-host",
						EndpointPort:       "main-backend-port",
						Key:                "main-backend-key",
						ProxyHost:          "proxy-host-value",
						ProxyPort:          "proxy-port-value",
						ProxyUser:          "proxy-user-value",
						ProxyPassword:      "proxy-password-value",
						ProxyUseDNS:        true,
						AdditionalBackends: backends,
					},
					OpenTelemetry: otlp,
				},
			},
			keysSecret: &corev1.Secret{},
			k8sBackends: []backend.K8SensorBackend{
				{
					EndpointHost: "main-backend-host",
					EndpointPort: "main-backend-port",
					EndpointKey:  "main-backend-key",
				},
				{
					ResourceSuffix: "-2",
					EndpointHost:   "additional-backend-2-host",
					EndpointPort:   "additional-backend-2-port",
					EndpointKey:    "additional-backend-2-key",
				},
				{
					ResourceSuffix: "-3",
					EndpointHost:   "additional-backend-3-host",
					EndpointPort:   "additional-backend-3-port",
					EndpointKey:    "additional-backend-3-key",
				},
				{
					ResourceSuffix: "-4",
					EndpointHost:   "additional-backend-4-host",
					EndpointPort:   "additional-backend-4-port",
					EndpointKey:    "additional-backend-4-key",
				},
			},
			expected: map[string][]byte{
				"configuration-disable-kubernetes-sensor.yaml": []byte("com.instana.plugin.kubernetes:\n    enabled: false\n"),
				"configuration-opentelemetry.yaml":             []byte("com.instana.plugin.opentelemetry:\n    enabled: false\n"),
				"com.instana.agent.main.sender.Backend-1.cfg":  []byte("host=main-backend-host\nport=main-backend-port\nprotocol=HTTP/2\nkey=main-backend-key\nproxy.type=HTTP\nproxy.host=proxy-host-value\nproxy.port=proxy-port-value\nproxy.dns=true\nproxy.user=proxy-user-value\nproxy.password=proxy-password-value\n"),
				"com.instana.agent.main.sender.Backend-2.cfg":  []byte("host=additional-backend-2-host\nport=additional-backend-2-port\nprotocol=HTTP/2\nkey=additional-backend-2-key\nproxy.type=HTTP\nproxy.host=proxy-host-value\nproxy.port=proxy-port-value\nproxy.dns=true\nproxy.user=proxy-user-value\nproxy.password=proxy-password-value\n"),
				"com.instana.agent.main.sender.Backend-3.cfg":  []byte("host=additional-backend-3-host\nport=additional-backend-3-port\nprotocol=HTTP/2\nkey=additional-backend-3-key\nproxy.type=HTTP\nproxy.host=proxy-host-value\nproxy.port=proxy-port-value\nproxy.dns=true\nproxy.user=proxy-user-value\nproxy.password=proxy-password-value\n"),
				"com.instana.agent.main.sender.Backend-4.cfg":  []byte("host=additional-backend-4-host\nport=additional-backend-4-port\nprotocol=HTTP/2\nkey=additional-backend-4-key\nproxy.type=HTTP\nproxy.host=proxy-host-value\nproxy.port=proxy-port-value\nproxy.dns=true\nproxy.user=proxy-user-value\nproxy.password=proxy-password-value\n"),
			},
		},
		{
			name: "Should create the config v1.Secret without Backend-N.cfg fields when nothing was specified",
			agent: instanav1.InstanaAgent{
				ObjectMeta: objectMeta,
				Spec: instanav1.InstanaAgentSpec{
					Agent:         instanav1.BaseAgentSpec{},
					OpenTelemetry: otlp,
					Prometheus:    prometheus,
				},
			},
			keysSecret: &corev1.Secret{},
			expected: map[string][]byte{
				"configuration-prometheus-remote-write.yaml":   []byte("com.instana.plugin.prometheus:\n    remote_write:\n        enabled: true\n"),
				"configuration-disable-kubernetes-sensor.yaml": []byte("com.instana.plugin.kubernetes:\n    enabled: false\n"),
				"configuration-opentelemetry.yaml":             []byte("com.instana.plugin.opentelemetry:\n    enabled: false\n"),
			},
		},
		{
			name: "Should render the external agent key and proxy credentials in Backend-1.cfg",
			agent: instanav1.InstanaAgent{
				ObjectMeta: objectMeta,
				Spec: instanav1.InstanaAgentSpec{
					Agent: instanav1.BaseAgentSpec{
						ProxyHost:    "proxy-host-value",
						ProxyPort:    "proxy-port-value",
						KeysSecret:   objectMeta.Name,
						ProxyUseDNS:  true,
						EndpointHost: "main-backend-host",
						EndpointPort: "main-backend-port",
					},
					OpenTelemetry: otlp,
				},
			},
			keysSecret: &corev1.Secret{
				Type:       corev1.SecretTypeOpaque,
				TypeMeta:   secretType,
				ObjectMeta: objectMeta,
				Data: map[string][]byte{
					"key":           []byte("key-from-secret"),
					"proxyUser":     []byte("proxy-user-value"),
					"proxyPassword": []byte("proxy-password-value"),
				},
			},
			k8sBackends: []backend.K8SensorBackend{
				{
					EndpointHost: "main-backend-host",
					EndpointPort: "main-backend-port",
				},
			},
			expected: map[string][]byte{
				"configuration-disable-kubernetes-sensor.yaml": []byte("com.instana.plugin.kubernetes:\n    enabled: false\n"),
				"configuration-opentelemetry.yaml":             []byte("com.instana.plugin.opentelemetry:\n    enabled: false\n"),
				"com.instana.agent.main.sender.Backend-1.cfg":  []byte("host=main-backend-host\nport=main-backend-port\nprotocol=HTTP/2\nkey=key-from-secret\nproxy.type=HTTP\nproxy.host=proxy-host-value\nproxy.port=proxy-port-value\nproxy.dns=true\nproxy.user=proxy-user-value\nproxy.password=proxy-password-value\n"),
			},
		},
		{
			name: "Should render the external proxy credentials in all Backend-N.cfg regardless of UseSecretMounts",
			agent: instanav1.InstanaAgent{
				ObjectMeta: objectMeta,
				Spec: instanav1.InstanaAgentSpec{
					UseSecretMounts: pointer.To(false),
					Agent: instanav1.BaseAgentSpec{
						ProxyHost:    "proxy-host-value",
						ProxyPort:    "proxy-port-value",
						KeysSecret:   objectMeta.Name,
						EndpointHost: "main-backend-host",
						EndpointPort: "main-backend-port",
						AdditionalBackends: []instanav1.BackendSpec{
							{
								EndpointHost: "additional-backend-1-host",
								EndpointPort: "additional-backend-1-port",
							},
						},
					},
					OpenTelemetry: otlp,
				},
			},
			keysSecret: &corev1.Secret{
				Type:       corev1.SecretTypeOpaque,
				TypeMeta:   secretType,
				ObjectMeta: objectMeta,
				Data: map[string][]byte{
					"key":           []byte("key-from-secret"),
					"key-1":         []byte("key-1-from-secret"),
					"proxyUser":     []byte("proxy-user-value"),
					"proxyPassword": []byte("proxy-password-value"),
				},
			},
			k8sBackends: []backend.K8SensorBackend{
				{
					EndpointHost: "main-backend-host",
					EndpointPort: "main-backend-port",
				},
				{
					ResourceSuffix: "-1",
					EndpointHost:   "additional-backend-1-host",
					EndpointPort:   "additional-backend-1-port",
				},
			},
			expected: map[string][]byte{
				"configuration-disable-kubernetes-sensor.yaml": []byte("com.instana.plugin.kubernetes:\n    enabled: false\n"),
				"configuration-opentelemetry.yaml":             []byte("com.instana.plugin.opentelemetry:\n    enabled: false\n"),
				"com.instana.agent.main.sender.Backend-1.cfg":  []byte("host=main-backend-host\nport=main-backend-port\nprotocol=HTTP/2\nkey=key-from-secret\nproxy.type=HTTP\nproxy.host=proxy-host-value\nproxy.port=proxy-port-value\nproxy.user=proxy-user-value\nproxy.password=proxy-password-value\n"),
				"com.instana.agent.main.sender.Backend-2.cfg":  []byte("host=additional-backend-1-host\nport=additional-backend-1-port\nprotocol=HTTP/2\nkey=key-1-from-secret\nproxy.type=HTTP\nproxy.host=proxy-host-value\nproxy.port=proxy-port-value\nproxy.user=proxy-user-value\nproxy.password=proxy-password-value\n"),
			},
		},

		{
			name: "Should use the v1.Secret provided key in the Backend-1.cfg when keysSecret has been specified",
			agent: instanav1.InstanaAgent{
				ObjectMeta: objectMeta,
				Spec: instanav1.InstanaAgentSpec{
					Agent: instanav1.BaseAgentSpec{
						ProxyHost:     "proxy-host-value",
						ProxyPort:     "proxy-port-value",
						ProxyUser:     "proxy-user-value",
						ProxyPassword: "proxy-password-value",
						ProxyUseDNS:   true,
						EndpointHost:  "main-backend-host",
						EndpointPort:  "main-backend-port",
						AdditionalBackends: []instanav1.BackendSpec{
							{
								EndpointPort: "additional-backend-2-port",
							},
							{
								EndpointHost: "additional-backend-3-host",
								EndpointPort: "additional-backend-3-port",
								Key:          "additional-backend-3-key",
							},
						},
					},
					OpenTelemetry: otlp,
				},
			},
			keysSecret: &corev1.Secret{
				Type:       corev1.SecretTypeOpaque,
				TypeMeta:   secretType,
				ObjectMeta: objectMeta,
				Data: map[string][]byte{
					"key": []byte("key-from-secret"),
				},
			},
			k8sBackends: []backend.K8SensorBackend{
				{
					ResourceSuffix: "",
					EndpointHost:   "main-backend-host",
					EndpointPort:   "main-backend-port",
				},
				{
					ResourceSuffix: "-2",
					EndpointPort:   "additional-backend-2-port",
				},
				{
					ResourceSuffix: "-3",
					EndpointHost:   "additional-backend-3-host",
					EndpointPort:   "additional-backend-3-port",
					EndpointKey:    "additional-backend-3-key",
				},
			},
			expected: map[string][]byte{
				"configuration-disable-kubernetes-sensor.yaml": []byte("com.instana.plugin.kubernetes:\n    enabled: false\n"),
				"configuration-opentelemetry.yaml":             []byte("com.instana.plugin.opentelemetry:\n    enabled: false\n"),
				"com.instana.agent.main.sender.Backend-1.cfg":  []byte("host=main-backend-host\nport=main-backend-port\nprotocol=HTTP/2\nkey=key-from-secret\nproxy.type=HTTP\nproxy.host=proxy-host-value\nproxy.port=proxy-port-value\nproxy.dns=true\nproxy.user=proxy-user-value\nproxy.password=proxy-password-value\n"),
				"com.instana.agent.main.sender.Backend-3.cfg":  []byte("host=additional-backend-3-host\nport=additional-backend-3-port\nprotocol=HTTP/2\nkey=additional-backend-3-key\nproxy.type=HTTP\nproxy.host=proxy-host-value\nproxy.port=proxy-port-value\nproxy.dns=true\nproxy.user=proxy-user-value\nproxy.password=proxy-password-value\n"),
			},
		},
		{
			name: "Should not add any backends when keys dont exist",
			agent: instanav1.InstanaAgent{
				ObjectMeta: objectMeta,
				Spec: instanav1.InstanaAgentSpec{
					Agent: instanav1.BaseAgentSpec{
						ProxyHost:     "proxy-host-value",
						ProxyPort:     "proxy-port-value",
						ProxyUser:     "proxy-user-value",
						ProxyPassword: "proxy-password-value",
						ProxyUseDNS:   true,
						EndpointHost:  "main-backend-host",
						EndpointPort:  "main-backend-port",
						AdditionalBackends: []instanav1.BackendSpec{
							{
								EndpointPort: "additional-backend-2-port",
							},
						},
					},
					OpenTelemetry: otlp,
				},
			},
			keysSecret: &corev1.Secret{},
			k8sBackends: []backend.K8SensorBackend{
				{
					EndpointHost: "main-backend-host",
					EndpointPort: "main-backend-port",
				},
				{
					ResourceSuffix: "-2",
					EndpointPort:   "additional-backend-2-port",
				},
			},
			expected: map[string][]byte{
				"configuration-disable-kubernetes-sensor.yaml": []byte("com.instana.plugin.kubernetes:\n    enabled: false\n"),
				"configuration-opentelemetry.yaml":             []byte("com.instana.plugin.opentelemetry:\n    enabled: false\n"),
			},
		},
	} {
		t.Run(
			test.name, func(t *testing.T) {
				statusManager := &mocks.MockAgentStatusManager{}
				defer statusManager.AssertExpectations(t)
				statusManager.On("SetAgentSecretConfig", mock.Anything)

				builder := NewConfigBuilder(&test.agent, statusManager, test.keysSecret, test.k8sBackends)

				actual := builder.Build().Get()

				expected := &corev1.Secret{
					Type:       corev1.SecretTypeOpaque,
					TypeMeta:   secretType,
					ObjectMeta: objectMetaConfig,
					Data:       test.expected,
				}

				assert.Equal(t, expected, actual)
			},
		)
	}
}

func TestAgentConfigBuildForOTEL(t *testing.T) {
	for _, test := range []struct {
		name          string
		openTelemetry instanav1.OpenTelemetry
		expected      map[string][]byte
	}{
		{
			name: "Should render OpenTelemetry configuration YAML-file when OpenTelemetry.Enabled is set to false but other fields are defined",
			openTelemetry: instanav1.OpenTelemetry{
				Enabled: instanav1.Enabled{Enabled: pointer.To(false)},
				HTTP: instanav1.OpenTelemetryPortConfig{
					Port: pointer.To(int32(4318)),
				},
			},
			expected: map[string][]byte{
				"cluster_name":                                 []byte("test-cluster"),
				"configuration-opentelemetry.yaml":             []byte("com.instana.plugin.opentelemetry:\n    enabled: false\n    http:\n        port: 4318\n"),
				"configuration.yaml":                           []byte("configuration-yaml-value"),
				"configuration-disable-kubernetes-sensor.yaml": []byte("com.instana.plugin.kubernetes:\n    enabled: false\n"),
				"com.instana.agent.main.sender.Backend-1.cfg":  []byte("host=main-backend-host\nport=main-backend-port\nprotocol=HTTP/2\nkey=main-backend-key\n"),
			},
		},
		{
			name: "Should have HTTP and GRPC disabled, when their fields have explicitly been set to false",
			openTelemetry: instanav1.OpenTelemetry{
				Enabled: instanav1.Enabled{Enabled: pointer.To(true)},
				GRPC: instanav1.OpenTelemetryPortConfig{
					Enabled: pointer.To(false),
				},
				HTTP: instanav1.OpenTelemetryPortConfig{
					Enabled: pointer.To(false),
				},
			},
			expected: map[string][]byte{
				"cluster_name":                                 []byte("test-cluster"),
				"configuration-opentelemetry.yaml":             []byte("com.instana.plugin.opentelemetry:\n    enabled: true\n    grpc:\n        enabled: false\n    http:\n        enabled: false\n"),
				"configuration.yaml":                           []byte("configuration-yaml-value"),
				"configuration-disable-kubernetes-sensor.yaml": []byte("com.instana.plugin.kubernetes:\n    enabled: false\n"),
				"com.instana.agent.main.sender.Backend-1.cfg":  []byte("host=main-backend-host\nport=main-backend-port\nprotocol=HTTP/2\nkey=main-backend-key\n"),
			},
		},
		{
			name: "Should render OpenTelemetry configuration YAML-file when OpenTelemetry.Enabled is set to false but GRPC is enabled",
			openTelemetry: instanav1.OpenTelemetry{
				Enabled: instanav1.Enabled{Enabled: pointer.To(false)},
				GRPC: instanav1.OpenTelemetryPortConfig{
					Enabled: pointer.To(true),
				},
			},
			expected: map[string][]byte{
				"cluster_name":                                 []byte("test-cluster"),
				"configuration-opentelemetry.yaml":             []byte("com.instana.plugin.opentelemetry:\n    enabled: false\n    grpc:\n        enabled: true\n"),
				"configuration.yaml":                           []byte("configuration-yaml-value"),
				"configuration-disable-kubernetes-sensor.yaml": []byte("com.instana.plugin.kubernetes:\n    enabled: false\n"),
				"com.instana.agent.main.sender.Backend-1.cfg":  []byte("host=main-backend-host\nport=main-backend-port\nprotocol=HTTP/2\nkey=main-backend-key\n"),
			},
		},
		{
			name: "Should omit HTTP from the configuration YAML-file when it didn't exist",
			openTelemetry: instanav1.OpenTelemetry{
				Enabled: instanav1.Enabled{Enabled: pointer.To(true)},
				GRPC: instanav1.OpenTelemetryPortConfig{
					Enabled: pointer.To(false),
				},
			},
			expected: map[string][]byte{
				"cluster_name":                                 []byte("test-cluster"),
				"configuration-opentelemetry.yaml":             []byte("com.instana.plugin.opentelemetry:\n    enabled: true\n    grpc:\n        enabled: false\n"),
				"configuration.yaml":                           []byte("configuration-yaml-value"),
				"configuration-disable-kubernetes-sensor.yaml": []byte("com.instana.plugin.kubernetes:\n    enabled: false\n"),
				"com.instana.agent.main.sender.Backend-1.cfg":  []byte("host=main-backend-host\nport=main-backend-port\nprotocol=HTTP/2\nkey=main-backend-key\n"),
			},
		},
	} {
		t.Run(
			test.name, func(t *testing.T) {
				statusManager := &mocks.MockAgentStatusManager{}
				defer statusManager.AssertExpectations(t)
				statusManager.On("SetAgentSecretConfig", mock.Anything)

				keysSecret := &corev1.Secret{}

				agent := instanav1.InstanaAgent{
					ObjectMeta: metav1.ObjectMeta{
						Name:      "instana-agent",
						Namespace: "instana-agent",
					},
					Spec: instanav1.InstanaAgentSpec{
						Cluster: instanav1.Name{
							Name: "test-cluster",
						},
						Agent: instanav1.BaseAgentSpec{
							EndpointHost:      "main-backend-host",
							EndpointPort:      "main-backend-port",
							Key:               "main-backend-key",
							ConfigurationYaml: "configuration-yaml-value",
						},
						OpenTelemetry: test.openTelemetry,
					},
				}
				builder := NewConfigBuilder(&agent, statusManager, keysSecret, []backend.K8SensorBackend{
					{
						ResourceSuffix: "",
						EndpointHost:   "main-backend-host",
						EndpointPort:   "main-backend-port",
						EndpointKey:    "main-backend-key",
					},
				})

				actual := builder.Build().Get()

				expected := &corev1.Secret{
					ObjectMeta: metav1.ObjectMeta{
						Name:      "instana-agent-config",
						Namespace: "instana-agent",
					},
					Type: corev1.SecretTypeOpaque,
					TypeMeta: metav1.TypeMeta{
						APIVersion: "v1",
						Kind:       "Secret",
					},
					Data: test.expected,
				}

				assert.Equal(t, expected, actual)
			},
		)
	}
}
