module github.com/skquad-ai/skquad/tool-gateway

go 1.26.8

toolchain go1.26.12

require (
	github.com/skquad-ai/skquad/shared v0.0.0
	github.com/stretchr/testify v1.12.1
)

require go.yaml.in/yaml/v3 v3.0.5 // indirect

replace github.com/skquad-ai/skquad/shared => ../shared
