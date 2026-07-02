CONTROLLER_GEN = go run sigs.k8s.io/controller-tools/cmd/controller-gen@v0.14.0
SETUP_ENVTEST  = go run sigs.k8s.io/controller-runtime/tools/setup-envtest@release-0.19
ENVTEST_K8S_VERSION = 1.29.x

.PHONY: build generate manifests test docker-build

build:
	go build -o bin/manager ./cmd

generate:
	$(CONTROLLER_GEN) object paths="./api/..."

manifests:
	$(CONTROLLER_GEN) crd rbac:roleName=itxom-dataset-operator paths="./api/..." paths="./internal/..." \
		output:crd:artifacts:config=config/crd/bases output:rbac:artifacts:config=config/rbac

test:
	KUBEBUILDER_ASSETS="$$($(SETUP_ENVTEST) use $(ENVTEST_K8S_VERSION) -p path)" \
		go test ./... -coverprofile cover.out

docker-build:
	docker build -t itxom-dataset-operator:dev .
