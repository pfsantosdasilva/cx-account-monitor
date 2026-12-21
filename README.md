# cx-account-monitor

Watches what each customer account is doing in real time — API calls, errors, response times, logins — and opens
an incident before the customer has to complain. Incidents are announced on the CX platform's event bus
(`incident.detected`), so the case pipeline opens a proactive support case.

Service 2 of 5 of a customer-support (CX) platform. Go on AWS serverless (Lambda, API Gateway, SQS, DynamoDB,
EventBridge), runs fully locally with Docker Compose. Work in progress.

## Run locally

Needs Go and Docker Compose; no AWS account. DynamoDB Local and ElasticMQ stand in for DynamoDB and SQS.

```sh
make dev                              # start the stack, create the table, serve on 127.0.0.1:8080
curl -s localhost:8080/healthz        # process is alive
curl -s localhost:8080/readyz         # table and telemetry queue are reachable
```

Stop the API with Ctrl+C, then `make down`. Settings come from `.env` if present, otherwise `.env.example`.

## Development

```sh
make fmt lint test build
make test-integration   # against the compose stack
```

## License

MIT — see [LICENSE](LICENSE).
