# cx-account-monitor

Watches what each customer account is doing in real time — API calls, errors, response times, logins — and opens
an incident before the customer has to complain. Incidents are announced on the CX platform's event bus
(`incident.detected`), so the case pipeline opens a proactive support case.

Service 2 of 5 of a customer-support (CX) platform. Go on AWS serverless (Lambda, API Gateway, SQS, DynamoDB,
EventBridge), runs fully locally with Docker Compose. Work in progress.

## Development

```sh
make fmt lint test build
```

## License

MIT — see [LICENSE](LICENSE).
