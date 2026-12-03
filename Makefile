COMPOSE=docker compose -f deploy/docker-compose.yml

up:
	$(COMPOSE) up --build

test:
	go test ./...

down:
	$(COMPOSE) down
