.PHONY: dev backend frontend build image clean install vet update

# Run both backend and frontend for local development
dev:
	@trap 'kill 0' EXIT; \
	$(MAKE) backend & \
	$(MAKE) frontend & \
	wait

# Run the Go backend
backend:
	cd backend && go run ./cmd/kcogs

# Run the React frontend dev server
frontend:
	cd frontend && npm run dev

# Install dependencies
install:
	cd frontend && npm install
	cd backend && go mod download

# Update dependencies to latest versions
update:
	cd backend && go get $$(go list -m -f '{{if not (or .Indirect .Main)}}{{.Path}}@latest{{end}}' all) && go mod tidy
	cd frontend && npx npm-check-updates -u && npm install

# Build for production (single binary with embedded frontend)
build:
	cd frontend && npm run build
	find backend/internal/api/dist -mindepth 1 ! -name .gitkeep -exec rm -rf {} +
	cp -r frontend/dist/. backend/internal/api/dist/
	cd backend && go build -o bin/kcogs ./cmd/kcogs

# Build the container image (set CONTAINER_TOOL=nerdctl or podman if needed)
CONTAINER_TOOL ?= docker
IMAGE ?= kcogs:dev
image:
	$(CONTAINER_TOOL) build --build-arg VERSION=$$(git describe --tags --always --dirty) -t $(IMAGE) .

# Run go vet and staticcheck on backend
vet:
	cd backend && go vet ./...
	cd backend && staticcheck ./...

# Clean build artifacts
clean:
	rm -rf backend/bin
	rm -rf frontend/dist
	rm -rf backend/internal/api/dist
	mkdir -p backend/internal/api/dist
	touch backend/internal/api/dist/.gitkeep
