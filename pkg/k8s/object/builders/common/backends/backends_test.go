/*
(c) Copyright IBM Corp. 2026
*/

package backend

import (
	"testing"

	"github.com/stretchr/testify/require"

	instanav1 "github.com/instana/instana-agent-operator/api/v1"
	"github.com/instana/instana-agent-operator/pkg/pointer"
)

func TestProxyCredentials(t *testing.T) {
	agent := &instanav1.BaseAgentSpec{
		KeysSecret:    "external-keys",
		ProxyHost:     "proxy.example.com",
		ProxyUser:     "inline-user",
		ProxyPassword: "inline-pass",
	}
	data := map[string][]byte{
		"proxyUser":     []byte("external-user"),
		"proxyPassword": []byte("external-pass"),
	}
	user, password := ProxyCredentials(agent, nil, data)
	require.Equal(t, "external-user", user)
	require.Equal(t, "external-pass", password)

	user, password = ProxyCredentials(agent, pointer.To(false), data)
	require.Equal(t, "inline-user", user)
	require.Equal(t, "inline-pass", password)

	delete(data, "proxyPassword")
	user, password = ProxyCredentials(agent, pointer.To(true), data)
	require.Equal(t, "inline-user", user)
	require.Equal(t, "inline-pass", password)
}
