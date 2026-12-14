.PHONY: okd-local faults performance okd-persistent ui-standalone standalone ui helm okd-helm test poc okd okd-deployment integration oidc recovery build

test:
	go test -race ./...
	go vet ./...

faults:
	bash hack/faults.sh

performance:
	bash hack/performance.sh

poc:
	bash hack/poc.sh

okd:
	bash hack/okd.sh "$(CONTEXT)"

okd-deployment:
	bash hack/okd.sh "$(CONTEXT)" deployment

ui-standalone:
	bash hack/ui.sh standalone

ui:
	bash hack/ui.sh

helm:
	bash hack/helm.sh

okd-local:
	bash hack/okd.sh "$(CONTEXT)" local

okd-persistent:
	bash hack/okd.sh "$(CONTEXT)" persistent

okd-helm:
	bash hack/okd.sh "$(CONTEXT)" helm

standalone:
	bash hack/integration.sh standalone

integration:
	bash hack/integration.sh

oidc:
	bash hack/oidc.sh

recovery:
	bash hack/recovery.sh

build:
	go build ./cmd/cred-broker
