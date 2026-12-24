---
title: File storage
description: Keep the files your apps save, such as uploads and pictures, in S3-compatible storage on your own server.
sidebar: { order: 11 }
---

Give an app somewhere to keep the files people upload. File storage speaks S3, the way of storing files that most frameworks already know, and connects to an app the way a database does. Files are kept in *buckets*, which are named folders. It runs [Garage](https://garagehq.deuxfleurs.fr/) on one of your servers.

## Create it

In the Control Center, choose **Create**, then **File storage**. Or:

```sh
slip db create --project shop --engine garage --backup daily files
```

Slipway makes a first bucket, named `files`, and its keys. When you deploy a repository whose `.env.example` asks for S3 settings, you can also choose **Use file storage** there.

## Connect an app

Open the storage's **Storage** tab and pick the app. Slipway adds these variables to it. The app gets them with its next deploy:

| Variable | What it is |
|---|---|
| `AWS_ENDPOINT_URL_S3` | The storage's private address |
| `AWS_ACCESS_KEY_ID`, `AWS_SECRET_ACCESS_KEY` | Its keys |
| `AWS_REGION` | `us-east-1`, which many libraries want to be told |
| `S3_BUCKET` | The bucket's name |

Recent versions of Amazon's S3 libraries read the first four by themselves:

```js
import { S3Client, PutObjectCommand } from '@aws-sdk/client-s3'

const s3 = new S3Client({})
await s3.send(new PutObjectCommand({ Bucket: process.env.S3_BUCKET, Key: 'hello.txt', Body: 'Hello' }))
```

If your app uses other names, refer to the storage's variables from them, such as `S3_ENDPOINT=${{files.AWS_ENDPOINT_URL_S3}}`.

### Path-style addresses

S3 libraries put the bucket's name before the address, as in `files.files.shop.internal`. That works for the first bucket. For buckets you add, and when you connect through a domain, turn on the library's *path-style* option, which puts the name after the address: `forcePathStyle: true` in JavaScript.

## Show files in a browser

The private address only works between your services. To let a browser open a file:

- **Send it through your app**, which reads it from the storage. Nothing else is needed.
- **Use signed links**, which open one file for a limited time. Give the storage a domain in its **Domains** tab, and make the links with that address and path-style on:

```js
import { S3Client, GetObjectCommand } from '@aws-sdk/client-s3'
import { getSignedUrl } from '@aws-sdk/s3-request-presigner'

const browser = new S3Client({ endpoint: 'https://files.example.com', forcePathStyle: true })
const link = await getSignedUrl(browser, new GetObjectCommand({ Bucket: process.env.S3_BUCKET, Key: 'photo.jpg' }), { expiresIn: 3600 })
```

Files are never public by themselves: without a signed link or the keys, the storage refuses. For uploads straight from a browser, also use your S3 library to set CORS rules on the bucket, which say which websites may do that.

## Back it up

The files are on one server, so turn on backups. They go to the bucket in **Settings → Backup storage**, which should be somewhere else: storage on the same server is lost with it. Only what changed is sent, encrypted. The storage keeps running while its files are copied, then stops for a moment for the last changes.

Keep the backups' password somewhere safe, or [back up Slipway](/operations/control-plane-backup/) too: without either, nobody can open them if you lose the server. An Admin finds the password below the list of backups.

A restore replaces all its files. Slipway backs up what is there first. A download holds the storage's own data, for a restore; to get at single files, use an S3 client. See [Backups and restores](/guides/backups-and-restores/).

## More buckets and keys

The key can make buckets, so `CreateBucket` in your S3 library works. For anything else, run Garage's own commands:

```sh
slip shell files -- /garage bucket list
slip shell files -- /garage key list
```

To change the keys, change `GARAGE_DEFAULT_ACCESS_KEY` and `GARAGE_DEFAULT_SECRET_KEY` together. With only one of them changed, the storage does not start. The old pair works until you delete it with `slip shell files -- /garage key delete --yes OLD_ACCESS_KEY`.

## Good to know

- There is one copy of each file, on the server the storage runs on. You can move it to another server in its **Settings** tab.
- The dashboard does not list the files. Any S3 client can, with the keys and the storage's domain.
- It keeps no older versions of a file, and has no bucket policies or ACLs (rules for who may read what).
- A copied environment or a preview gets its own, empty storage with its own keys.

## Learn more

- [ADR-092: File storage that connects like a database](/adr/0092-file-storage/)
