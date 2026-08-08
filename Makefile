# All project AWS resources live in us-west-2, regardless of the caller's
# default AWS profile region.
override AWS_REGION := us-west-2
override AWS_DEFAULT_REGION := us-west-2
export AWS_REGION AWS_DEFAULT_REGION

.PHONY: build build-web build-lambda clean dev dev-api dev-web

# Vite runs on :5173 with HMR and proxies Go routes to :8080. Air is used for
# Go reloads when installed; otherwise the API runs with `go run`.
dev:
	$(MAKE) --no-print-directory -j2 dev-api dev-web

dev-api:
	cd lambda && if command -v air >/dev/null 2>&1; then exec air; else exec go run ./cmd/server; fi

dev-web:
	cd web && npm run dev

# The API binary embeds the Svelte output, so the web build is an explicit
# prerequisite of every Lambda build. This is also the entry point used by CI.
build: build-lambda

build-web:
	scripts/build-web.sh

build-lambda: build-web
	scripts/build-lambda.sh

clean:
	rm -rf lambda/build web/dist lambda/internal/webapp/dist packaged.yml
	mkdir -p lambda/internal/webapp/dist
	touch lambda/internal/webapp/dist/.keep
