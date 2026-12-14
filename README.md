# cred-broker

[简体中文](README.zh-CN.md)

cred-broker lets an AI gateway inject a user's API key into MCP tool calls. The agent only needs its Gateway Key.

## What problem does it solve?

Alice and Bob share one MCP endpoint. They each bind their own API key to the same search tool, so the provider bills them separately. Either user can rotate their key without changing the agent's configuration.

## Install

Use Helm 3 and kubectl with a Linux amd64 Kubernetes cluster.

```sh
helm upgrade --install cred-broker https://github.com/chizhang21/cred-broker/releases/download/v0.1.0/cred-broker-0.1.0.tgz \
  -n cred-broker --create-namespace --wait
```

By default, replacing the Pod clears local data. To keep it, add `--set persistence.enabled=true` on first install.

## Use

Print the login password, then keep the port forward running.

```sh
kubectl -n cred-broker exec deploy/cred-broker -c broker -- /cred-broker local-password
kubectl -n cred-broker port-forward svc/cred-broker-management 8443:8443
```

Open [https://127.0.0.1:8443](https://127.0.0.1:8443) and sign in with the printed password. The UI uses a self-signed certificate. Add a test key for `search`, select `local` and bind `query` to the key.

The default single-user mode lets you manage credentials without calling an upstream service. For live tool calls, [connect Agentgateway](docs/getting-started.md), the first supported AI gateway.
