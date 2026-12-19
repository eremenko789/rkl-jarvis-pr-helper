.PHONY: docker-build docker-run docker-compose

docker-build:
	docker build --network host -t $(IMAGE) .

docker-run: docker-compose

docker-compose:
	docker compose up -d --build
