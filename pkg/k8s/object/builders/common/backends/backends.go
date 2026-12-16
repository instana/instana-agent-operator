/*
(c) Copyright IBM Corp. 2024
(c) Copyright Instana Inc. 2024
*/

package backend

import (
	instanav1 "github.com/instana/instana-agent-operator/api/v1"
	"github.com/instana/instana-agent-operator/pkg/k8s/object/builders/common/constants"
)

// ProxyCredentials resolves a complete pair for the operator-rendered Backend-N.cfg.
// The cfg files are always rendered by the operator (the agent entrypoint only symlinks them), so the result
// must not depend on UseSecretMounts. Never combine a username from one source with a password from another.
func ProxyCredentials(
	agent *instanav1.BaseAgentSpec,
	data map[string][]byte,
) (string, string) {
	if agent.KeysSecret != "" && agent.ProxyHost != "" {
		user, password := data[constants.SecretKeyProxyUser], data[constants.SecretKeyProxyPassword]
		if len(user) > 0 && len(password) > 0 {
			return string(user), string(password)
		}
	}
	return agent.ProxyUser, agent.ProxyPassword
}

func NewK8SensorBackend(
	ResourceSuffix string,
	EndpointKey string,
	DownloadKey string,
	EndpointHost string,
	EndpointPort string,
) *K8SensorBackend {
	return &K8SensorBackend{
		ResourceSuffix: ResourceSuffix,
		EndpointKey:    EndpointKey,
		DownloadKey:    DownloadKey,
		EndpointHost:   EndpointHost,
		EndpointPort:   EndpointPort,
	}
}

type K8SensorBackend struct {
	ResourceSuffix string
	EndpointKey    string
	DownloadKey    string
	EndpointHost   string
	EndpointPort   string
}

func NewRemoteSensorBackend(
	ResourceSuffix string,
	EndpointKey string,
	DownloadKey string,
	EndpointHost string,
	EndpointPort string,
) *RemoteSensorBackend {
	return &RemoteSensorBackend{
		ResourceSuffix: ResourceSuffix,
		EndpointKey:    EndpointKey,
		DownloadKey:    DownloadKey,
		EndpointHost:   EndpointHost,
		EndpointPort:   EndpointPort,
	}
}

type RemoteSensorBackend struct {
	ResourceSuffix string
	EndpointKey    string
	DownloadKey    string
	EndpointHost   string
	EndpointPort   string
}
