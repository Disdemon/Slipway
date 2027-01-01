---
title: The Slipway API
description: Deploy, configure and watch everything in Slipway from your own scripts, with an API token.
sidebar: { label: Start here, order: 0 }
---

Everything the dashboard and `slip` do goes through one HTTP API, and you can use all of it. These pages are made from Slipway's newest source. The version you run may have a little less: its own dashboard has [its own reference](#make-a-client).

## Make a token

Open **Settings** and make an API token, or run:

```sh
slip tokens create ci --project shop --expires 90d
```

It is shown once. Keep it in your CI's secrets, or for now in your shell, and send it with every request. Put your own dashboard's address in place of `slip.example.com`:

```sh
export SLIP_TOKEN=...
curl https://slip.example.com/api/v1/projects \
  -H "Authorization: Bearer $SLIP_TOKEN"
```

A token can do what the member it belongs to can. `--read-only` and `--project` make one that can do less. Each route here names the role it needs: Viewer, Developer or Admin. The Owner can do what an Admin can.

## Deploy from CI

This gives the service `web` of the project `shop` a new image, waits until it runs, and fails when it does not. It needs [jq](https://jqlang.org).

```sh
#!/bin/sh
set -eu
web=https://slip.example.com/api/v1/projects/shop/services/web
auth="Authorization: Bearer $SLIP_TOKEN"

# When the request is refused, show why and stop.
out=$(curl --fail-with-body -sS -X PUT "$web/image" -H "$auth" \
  -d '{"image": "ghcr.io/acme/shop:1.4.2"}') || { printf '%s\n' "$out" >&2; exit 1; }
number=$(printf '%s' "$out" | jq .deploy.number)

# Look every 3 seconds, for 10 minutes at most.
status=pending
tries=0
while [ "$status" = pending ] && [ "$tries" -lt 200 ]; do
  sleep 3
  tries=$((tries + 1))
  out=$(curl --fail-with-body -sS "$web/deploys" -H "$auth") || continue
  status=$(printf '%s' "$out" | jq -r ".deploys[] | select(.number == $number) | .status")
done

echo "Deploy $number: $status"
[ "$status" = succeeded ]
```

A deploy is `pending`, then `succeeded` or `failed`. It is `superseded` when a newer one took its place before it was done.

Give every version a tag of its own. Setting the image a service already has makes no new deploy, so with a tag like `latest` the script would report the deploy from before. To fetch such a tag again, [deploy again](/api/deploys/#deploy-again) with `{"newest": true}`.

## Create a service

```sh
curl -X PUT https://slip.example.com/api/v1/projects/shop/services/web \
  -H "Authorization: Bearer $SLIP_TOKEN" \
  -d '{"image": "nginx:1.29", "domains": [{"host": "shop.example.com", "port": 80}]}'
```

The project has to be there already: [create it](/api/projects/#create-a-project) first. On a service that exists, this replaces all of it, and anything you leave out goes back to its default. To change one thing, use the route for it, such as [the image](/api/services/#set-the-image) or [the variables](/api/services/#set-variables-and-secrets).

Add `"new": true` if the service must not be there yet. If the name is taken, the answer is 409 and nothing changes.

## Good to know

- **Environments.** Most routes about a service take `?environment=staging`. Without it they work on production.
- **Changes deploy at once.** Routes that take `?review=auto` can have it wait with the others, in an environment that reviews its changes.
- **Send only what changes.** Of a route with `PATCH`, leave out what should stay as it is. For variables, `change_env` sets the names you give and removes those set to `null`: `{"change_env": {"LOG_LEVEL": "debug", "OLD": null}}`. With `env` you send the whole list, and a variable that is not in it is removed.
- **Secret values are not returned.** Showing a service names its secrets and leaves out their values. An Admin can [export a project](/api/projects/#export-a-project-as-plain-compose-files) with them. A Developer can still read them inside a running service, through its shell or files, so give out a Developer token with that in mind. A new token, a recovery key and the passwords of a new app are returned once, when they are created.
- **Unknown fields are an error.** A field Slipway does not know is refused, so a typo does not pass unseen. Where a field is needed and missing, the message says so.

## When something is wrong

When all is well the status is 200 or 201, 202 for something that has started and is not done, or 204 with an empty answer. Otherwise it is 400 or more, and the answer says what is wrong:

```json
{ "error": "service shop/web does not exist" }
```

| Status | Meaning |
| --- | --- |
| 400 | The request is not right. The message says what to change. |
| 401 | There is no token, or it is not valid any more. |
| 403 | The token's member may not do this. |
| 404 | It does not exist, or the token cannot reach its project. |
| 409 | Something else changed in the meantime, or is in the way. |
| 429 | Too many requests at once. Wait a little and try again. |
| 500 | Something broke in Slipway. Its log says what. |
| 503 | A server or service it needs cannot be reached now. |

## Make a client

The whole reference is one [OpenAPI 3.1 file](/openapi.json), which tools can turn into a client for your language. Your own dashboard has the one of its version at `/api/v1/openapi.json`.

AI agents can use [Slipway's MCP server](/guides/ai/) instead.
