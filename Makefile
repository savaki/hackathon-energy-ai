# All project AWS resources live in us-west-2, regardless of the caller's
# default AWS profile region.
override AWS_REGION := us-west-2
override AWS_DEFAULT_REGION := us-west-2
export AWS_REGION AWS_DEFAULT_REGION

.PHONY: build build-web build-lambda clean dev dev-api dev-web fetch

# Vite runs on :5173 with HMR and proxies Go routes to :8080. Air is used for
# Go reloads when installed; otherwise the API runs with `go run`.
dev:
	$(MAKE) --no-print-directory -j2 dev-api dev-web

dev-api:
	cd lambda && if command -v air >/dev/null 2>&1; then exec air; else exec go run ./cmd/server; fi

dev-web:
	cd web && npm run dev

# Convenience wrapper for environments where make is available. CI and local
# builds can invoke scripts/build.sh directly without requiring make.
build:
	scripts/build.sh

build-web:
	scripts/build-web.sh

build-lambda: build-web
	scripts/build-lambda.sh

# Inserts the same request row used by the daily schedule. Override SCOPE to
# replay a particular UTC day: make fetch SCOPE=2026-08-08.
fetch:
	ENV="$(or $(ENV),dev)" REPO="$(or $(REPO),hackathon-energy-ai)" SCOPE="$(SCOPE)" scripts/request-fetch.sh

clean:
	rm -rf lambda/build web/dist lambda/internal/webapp/dist packaged.yml
	mkdir -p lambda/internal/webapp/dist
	touch lambda/internal/webapp/dist/.keep
