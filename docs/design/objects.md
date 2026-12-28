# How things get another place in an object store

This belongs to `engine.md`, section 8, "Moving, deleting and the trash". It is about S3 and everything that speaks it: AWS, MinIO, Wasabi, Ceph, R2, Spaces, B2 through S3. Built so far are the requests to the service. The try-out of a bucket, the two ways that use the requests, and the queue come next, and until then nothing is moved or deleted in a bucket. *Tried* means that a server of our own has shown it, in a test or in a trial before, and *read* that it is in the documents of AWS or in the source of rclone. Five servers that people run themselves were asked too, MinIO among them, see "Real servers". Nobody has asked a real service so far: that comes before anybody says that it works there, see "Tests".

An object store has no folders and no rename. A folder is only the beginning of names, and a new name is a copy and a deletion for each object. So one rename can take hours, and the engine can end in the middle of it.

## What a folder is

- *Everything whose key begins with `name/`*, also the marker `name/` itself, a trash of ours in it, and names such as `a//b`. The engine reads the keys itself, without rclone, and carries the rest of each key over byte by byte.
- *A name is taken* if the key `name` is there, or if any key begins with `name/`. That takes two lists with one key each.
- *A new folder* is a marker: one `PUT` of `name/` with 0 bytes, the type `application/x-directory` and `If-None-Match: *`. Nobody makes one without being asked. A folder without a marker disappears with its last object.
- *Refused before the first request that changes something*, with the first such name: a part of a name that is `.` or `..`, because some programs and proxies read it as another path; a new key of more than 1,024 bytes; a name that XML cannot carry, or that is no valid UTF-8, whether it is the old or the new one; more than 500,000 objects at once, because the lists are in memory (about 80 MB for 100,000, *tried*); for a copy also an object in an archive class, unless the list says that it is restored (`RestoreStatus`; its class stays the same, *read*), and one that has no ETag in the list, because nobody could prove its copy (*tried*: rclone's own server over a storage without hashes).

## Which way

The engine asks for the versioning of the bucket before each deletion (`Store`).

| | `versions` | `copy` |
|---|---|---|
| When | `GetBucketVersioning` says `Enabled`, and has no exceptions | everything else: exceptions, no versions, `Suspended`, no right to ask, or a server that does not know the question |
| Delete | a marker on each object | copy to `<folder>/.filebridge-trash/<operation>/<name>`, then remove the originals |
| Put back | take the markers away | the same copy, the other way round |
| Delete for good | what our markers hide, by the ids of the versions | everything below the place in the trash |
| Rename, move | as by copy; to remove an original means a marker | copy, then remove the originals |

*Exceptions* are `ExcludedPrefixes` and `ExcludeFolders` of MinIO: a deletion of such a key is for good and leaves no marker, although the bucket says `Enabled` (*read*, and *tried* with a server that does the same). The library drops them, so the engine reads them from the answer itself. `Store` also says how long: for a bucket that keeps versions the shortest `NoncurrentDays`, or `DelMarkerExpiration` of MinIO, of all rules that can be about the thing, and otherwise the shortest `Expiration` of those that can be about its place in the trash (`GetBucketLifecycleConfiguration`, asked for at most once an hour, and after an error again the next time; by copy nobody waits for a server that has no good answer). A key that may not read the rules is not the same as a bucket without rules.

An answer about versions counts only if it is one: a page of a proxy would say that the bucket keeps nothing. Where the key may not ask for them, but an answer to an upload or a deletion names a version, the bucket counts as `Suspended`. Without such an answer it counts as one that keeps nothing. Where the bucket says that it keeps none, or the server does not know the question, a version in an answer means nothing (`noIDs`): Garage names one for everything new, and takes what is there to see if somebody deletes that one. So there everything goes by its ETag, and everybody waits after a deletion without an answer.

## Every request

All requests are our own and go through the client that rclone has opened, with its keys, region, address and transport. Each one is sent once (`aws.NopRetryer`): rclone sends a `DELETE` again after a lost answer, and deletes what somebody has written meanwhile (*tried*). Before the first one for a bucket, one small list goes through rclone, because only an answer to rclone makes it change to the region of the bucket (*read*; no local server can show it).
- *Copy:* `CopyObject` with `x-amz-copy-source-if-match: <ETag>` and `If-None-Match: *`. A version with an id of its own needs no condition: it never changes, and a server could compare the ETag of what can be seen. The service carries metadata, headers and tags over. The request names the class from the list, but only one that the library knows, because MinIO shows the name of a tier there and refuses it (*read*), and the options `acl`, `server_side_encryption`, `sse_kms_key_id` and `requester_pays` of the connection. A server that refuses the condition for a new name (400 or 501) gets the copy without it, and counts as one that ignores it. An answer 200 can have an error in it; the library finds that (*read*). After a 409 the next list decides, as after a lost answer. `InvalidObjectState` has the text for archived files: no list shows the archive tiers of INTELLIGENT_TIERING.
- *Above `copy_cutoff`,* which rclone has set for the server (mostly 4,768 MiB, and no limit where no copy in parts exists): `HeadObject` and `GetObjectTagging` of the original (400, 405 and 501 mean no tags), `CreateMultipartUpload` with its headers, metadata, tags and class, `UploadPartCopy` for parts of 512 MiB, or larger ones if there would be more than 10,000 or than `max_upload_parts` of the connection, each with the condition for the original, one `HeadObject` whether the original is still the same and one whether a visible new name is still free, because the try-out does not see whether the server looks at the conditions here, and `CompleteMultipartUpload` with `If-None-Match: *`. The first one also compares the time of the last change: if somebody has changed the original and then changed it back, its ETag is the old one, and the parts can be of two contents. If a server does not know the condition for a part (501, perhaps R2) or for the end, that request goes without it. `Expires` goes over as it is, because many programs write `0` there, which the library does not take for a time. The id is saved before the first part. The next call ends an unfinished one with `AbortMultipartUpload` and begins that object again. If the service refuses that for good (`s3:AbortMultipartUpload`), the parts stay, and the call notes it (`partsStay`). rclone's own copy in parts loses the headers and all tags (*tried*).
- *The marker of a folder* cannot be copied in SeaweedFS (404), although it is in the list. So if a copy of one finds nothing, and the original is there, the new one is made with the type and the metadata of the old one. There a folder also has its name as soon as something is in it. If a list shows no marker then, it is made without the condition, because it has nothing in it that could be lost.
- *Remove:* `DeleteObjects` for up to 1,000 keys, each with its ETag. Markers, copies that are taken back and what is in the trash go by their version id instead, if they have one; `null` counts as one only in the trash, also for a marker, because everywhere else somebody can have written a new version with that id. If the service refuses that id, for example because the bucket locks everything new (`AccessDenied`, and `InvalidRequest` at MinIO), it goes by its ETag, and a marker hides it. Before that the engine asks for the versions once more, because a marker can replace something and an id cannot. The copy stays in the bucket then, and a warning says so before. The library sends only a CRC32 with it, and older servers want `Content-MD5`, so `smithyhttp.AddContentChecksumMiddleware` adds that (*tried*). If a server refuses the request as a whole all the same (400 or 501), one key goes alone with `DeleteObject`, and if that works, all others do too. If that begins only after the try-out, nobody knows whether the server looks at the ETag there. So each one goes right after a `HeadObject` until a 412 has shown it, and the bucket counts as one without conditions. If the server refuses the ETag there, it goes without it, after another look. A 400 about the sign-in, such as `ExpiredToken`, is never taken for a request that the server does not know. rclone never uses the large request (*read*), so nobody knows how many servers that is about.
- *Lists:* `ListObjectsV2` and `ListObjectVersions` without a delimiter, or `ListObjects` if rclone has `list_version` 1 for the server, `encoding-type=url`; names are decoded only if the answer says that they are encoded. A server that does not know the question for what is restored (`RestoreStatus`) gets the list without it. The library puts versions and markers into two lists, and with that their order is lost. So the engine reads the order from the answer itself, through an `HTTPClient` around that of the client (*tried*). The name for the next page comes encoded and has to be decoded first, or the list never ends (*tried*; the paginator of the library does not do it). A page that is not the last one, but names no next one, is an error, or a folder would end after 1,000 names (*tried*). If the entry that `IsLatest` names is not the first one of its key, the order is turned round, and if it is the last one neither, the bucket is refused. Versity sends all markers of a page and then all versions, and its times are whole seconds. But its ids are ULIDs, which begin with the time, so they say what was between what (`inOrder`). Only a version from before the time of the versions has none. If it could be on both sides of a marker of the same second, the bucket is refused. While SeaweedFS is at work on a name, its list calls none of the versions the latest one (*tried*). So the engine asks for such a name again, up to five times within three seconds, before it refuses anything or takes the bucket for one without markers.
- *The body of a request* is only read and may not write itself (`bodyReader`). The library closes it as soon as an answer begins, and if the service is very fast, Go then cuts the connection in the middle of the answer (*tried*: 3 to 9 of 40 large deletions had no answer, and each of them made everybody wait two minutes).
- Up to 16 requests at a time for one connection. A copy has nine and a half minutes, everything else half a minute, and a `DeleteObjects` a quarter of a second more for each key. But the client of rclone gives up after five minutes without a sign of the service (*read*). That counts as a lost answer, so the next list decides, and a very slow service can need several calls for one large object.

## Which servers cannot do it

| What | How it is found out | What the user reads |
|---|---|---|
| Directory buckets, `versions`, `version_at`, `version_deleted`, `sse_customer_*` in the connection | the options | `cannot_move`: `this connection has the option … on, and with that filebridge cannot move or delete anything or make folders; make a connection without it` |
| Lists without a next page | the first large list | `cannot_move`: `this server cannot list more than 1,000 files, so "photos" cannot be moved or deleted` |

## Real servers

What the servers do that people run themselves. All of it was tried on 27 December 2026, on Linux, without root and with one disk in memory. MinIO is the last program that was released: its repository is archived.

| | MinIO 2025-09-07 | Versity 1.12.0 | SeaweedFS 4.59 | RustFS 1.1.0 | Garage 2.6.0 |
|---|---|---|---|---|---|
| New name: upload | kept | kept | kept | kept | **ignored** |
| New name: copy | **ignored** | kept | kept | kept | **ignored** |
| New name: end of a copy in parts | kept | kept | kept | kept | refused with 404 as soon as somebody writes that name |
| ETag of the original, also for a part | kept | kept | kept | kept | kept |
| ETag of what is deleted, one or many | **ignored** | kept | kept | kept | **ignored** |
| Versions, markers | yes | yes | yes | yes | no (501) |
| List of versions | mixed | **markers first** | mixed | mixed | no (501) |
| Versions of folder markers | no | yes | no | no | – |
| Copy of a folder marker | yes | yes | **no (404)** | yes | yes |
| Metadata and tags of a copy | both | both | both | both | no tags (501) |
| Question for the rules of the bucket | known | unknown (501) | known | known | known |
| Refusal for a locked version | `InvalidRequest` | `AccessDenied` | `AccessDenied` | `AccessDenied` | – |
| `a//b` | refused | becomes `a/b` | becomes `a/b` | refused | kept |
| A part of a name with more than 255 bytes | refused | refused | refused for an upload, kept for a copy | refused | kept |
| Needs, to start | one program of 111 MB, 0.2 s | 76 MB, 0.1 s | 175 MB, 2 s, eight ports, sockets in `/tmp` | 754 MB, 0.1 s | 71 MB, 0.1 s, a file with settings |

- *Uploads to MinIO* under a condition lock the name until they end. The look at the name before the last bytes gets no answer then, so the upload goes on without it, see "Nothing is overwritten" in `engine.md`.
- *SeaweedFS* also makes `/` of `\`. A folder stays there when the last thing in it has gone. So the list still shows it, empty, after everything in it was moved or deleted, and a file that shall get its name only if nothing has it is refused (412).

## Where it is

| What | Where |
|---|---|
| the client of rclone, the options and the translation of names | `internal/rcl/s3.go` |
| every request, what an answer means (`outcomeOf`, `isOnItsWay`) | `internal/rcl/transfer/store_s3.go`; the order of versions in `store_order.go` beside it |
| counting, new folders, what is refused | `internal/rcl/transfer/store.go` |

## Tests

**The server** is `internal/s3test`: lists, versions, markers, copies also in parts, tags, conditions, `DeleteObjects`. Its switches are what services do differently: versions on, off, suspended or with exceptions, conditions that are ignored or refused, also only in some requests, requests that it does not know, bad lists, rights that are missing, locks, archives, ETags by chance and rules of the bucket. What the real servers have shown is there too: `MarkersFirst`, `NoNullID`, `AnyVersion` and `RealFolders`. `gofakes3` cannot be used for it: it ignores version ids and conditions for copies, and panics after a marker was deleted (*tried*).

**Missing:** one run by hand against a real service, before anybody says that it works there. It begins with what only a service can say: `DeleteObjects` with ETags, the try-out, a bucket in another region and a copy of more than 5 GB in parts. Nothing was tried with 100,000 objects either.
