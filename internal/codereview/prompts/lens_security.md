# Lens: security (id: `security`)

Security vulnerabilities introduced by the change, reachable from an attacker-controlled input: missing or incorrect authentication/authorization checks (including checks on the wrong resource or user), injection (SQL, command, template, header, log), path traversal, SSRF, XSS, unsafe deserialization, secrets or tokens leaked into logs/responses/client code, insecure defaults, broken crypto or comparison of secrets, permission/tenant isolation mistakes, data exposed to the wrong user.

Do not report: hardening suggestions without an exploit path, denial-of-service via resource exhaustion unless trivially triggerable, issues requiring an already-compromised host, or missing rate limiting.
