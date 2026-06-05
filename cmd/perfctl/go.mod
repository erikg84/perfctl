module github.com/dallaslabs/perfctl/cmd

go 1.26.3

require (
	github.com/dallaslabs/perfctl/pkg v0.0.0
	github.com/spf13/cobra v1.8.1
)

require (
	github.com/inconshreveable/mousetrap v1.1.0 // indirect
	github.com/spf13/pflag v1.0.5 // indirect
)

replace github.com/dallaslabs/perfctl/pkg => ../../pkg/perfctl
