package config

import (
	"testing"

	"github.com/stretchr/testify/require"
)

func TestParsePlatformServices(t *testing.T) {
	t.Parallel()
	got := parsePlatformServices(" control-plane=skquad/skquad-api-server , browser=skquad-browser/skquad-browser-service,bad,=ns/x,id=ns,id2=/dep,")
	require.Equal(t, []PlatformService{
		{ID: "control-plane", Namespace: "skquad", Deployment: "skquad-api-server"},
		{ID: "browser", Namespace: "skquad-browser", Deployment: "skquad-browser-service"},
	}, got)
	require.Nil(t, parsePlatformServices(""))
}
