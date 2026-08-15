BUILD := $(shell git rev-parse --short HEAD 2>/dev/null || echo unknown)

build:
	podman build --platform linux/amd64 --build-arg BUILD=$(BUILD) -t emailserviceo365 .

test:
	go test ./...
	go vet ./...

deploy:
	aws ecr get-login-password --region ap-southeast-2 --profile core | podman login --username AWS --password-stdin 668418223955.dkr.ecr.ap-southeast-2.amazonaws.com
	podman tag emailserviceo365:latest 668418223955.dkr.ecr.ap-southeast-2.amazonaws.com/emailserviceo365:latest
	podman push 668418223955.dkr.ecr.ap-southeast-2.amazonaws.com/emailserviceo365:latest