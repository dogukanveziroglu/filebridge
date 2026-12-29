//go:build unix

package acceptance

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"log"
	mathrand "math/rand/v2"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/s3test"
	"github.com/dogukanveziroglu/filebridge/internal/wire"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/aws/ratelimit"
	"github.com/aws/aws-sdk-go-v2/aws/retry"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/aws/aws-sdk-go-v2/service/s3/types"
	smithyhttp "github.com/aws/smithy-go/transport/http"
)

// These tests use the object stores that people run themselves, as far as they are installed. The CI has MinIO and Versity, see
// scripts/ci-packages.sh. SeaweedFS puts sockets into /tmp, whatever one asks for. See "Real servers" in
// docs/design/objects.md.

// objectServer is one of them, and how to start it.
type objectServer struct {
	program  string
	provider string // of rclone
	region   string
	ports    int // how many it needs besides the one for S3
	// run returns the arguments and the environment. All files of the server are in own, which has the empty folders "data",
	// "versions" and "meta".
	run func(own string, port []string, id, secret string) (args, env []string)
}

const ownAddress = "127.0.0.1:"

var objectServers = map[string]objectServer{
	"MinIO": {program: "minio", provider: "Minio", region: "us-east-1", ports: 1, run: func(own string, port []string, id, secret string) (args, env []string) {
		return []string{"server", "--quiet", "--address", ownAddress + port[0], "--console-address", ownAddress + port[1], own + "/data"},
			[]string{"MINIO_ROOT_USER=" + id, "MINIO_ROOT_PASSWORD=" + secret, "MINIO_BROWSER=off", "MINIO_UPDATE=off", "MINIO_CI_CD=1"}
	}},
	"Versity": {program: "versitygw", provider: "Other", region: "us-east-1", run: func(own string, port []string, id, secret string) (args, env []string) {
		return []string{"--port", ownAddress + port[0], "--quiet", "posix", "--versioning-dir", own + "/versions", own + "/data"},
			[]string{"ROOT_ACCESS_KEY=" + id, "ROOT_SECRET_KEY=" + secret}
	}},
	"SeaweedFS": {program: "weed", provider: "SeaweedFS", region: "us-east-1", ports: 7, run: func(own string, port []string, id, secret string) (args, env []string) {
		args = []string{"-logtostderr", "server", "-ip=127.0.0.1", "-ip.bind=127.0.0.1", "-dir=" + own + "/data", "-master.telemetry=false", "-master.volumeSizeLimitMB=64", "-s3", "-s3.port.iceberg=0"}
		for i, name := range []string{"s3.port", "s3.port.grpc", "master.port", "volume.port", "volume.port.grpc", "filer.port", "filer.port.grpc", "master.port.grpc"} {
			args = append(args, "-"+name+"="+port[i])
		}
		return args, []string{"AWS_ACCESS_KEY_ID=" + id, "AWS_SECRET_ACCESS_KEY=" + secret}
	}},
	"Garage": {program: "garage", provider: "Other", region: "garage", ports: 1, run: func(own string, port []string, id, secret string) (args, env []string) {
		settings := fmt.Sprintf("metadata_dir = %q\ndata_dir = %q\ndb_engine = \"sqlite\"\nreplication_factor = 1\nrpc_bind_addr = %q\nrpc_secret = %q\n[s3_api]\ns3_region = \"garage\"\napi_bind_addr = %q\n",
			own+"/meta", own+"/data", ownAddress+port[1], secret, ownAddress+port[0])
		if err := os.WriteFile(own+"/conf", []byte(settings), 0o600); err != nil {
			panic(err)
		}
		return []string{"-c", own + "/conf", "server", "--single-node", "--default-bucket"},
			[]string{"GARAGE_DEFAULT_ACCESS_KEY=" + id, "GARAGE_DEFAULT_SECRET_KEY=" + secret, "GARAGE_DEFAULT_BUCKET=" + s3test.Bucket}
	}},
	"RustFS": {program: "rustfs", provider: "Other", region: "us-east-1", run: func(own string, port []string, id, secret string) (args, env []string) {
		return []string{"server", "--address", ownAddress + port[0], own + "/data"},
			[]string{"RUSTFS_ACCESS_KEY=" + id, "RUSTFS_SECRET_KEY=" + secret, "RUSTFS_CONSOLE_ENABLE=false"}
	}},
}

// realBucket is a bucket at a real server, with a client of its own that looks into it. It has the same name as that of s3test.
type realBucket struct {
	t           *testing.T
	client      *s3.Client
	looks       *s3.Client        // only for questions: it asks again if the server has no time, or an error while it is at work on the same files
	options     map[string]string // of the connection
	hasVersions bool              // the server knows the question for them

	mu   sync.Mutex
	hold func(*http.Request) // see at
}

// start starts a server with an empty bucket.
func (o objectServer) start(t *testing.T, versioning s3test.Versioning, hasLocks bool) *realBucket {
	t.Helper()
	some := make([]byte, 44)
	_, _ = rand.Read(some)
	id, secret := "GK"+hex.EncodeToString(some[:12]), hex.EncodeToString(some[12:]) // the form that Garage wants
	for range 5 {
		own := t.TempDir()
		for _, folder := range []string{"data", "versions", "meta"} {
			if err := os.Mkdir(filepath.Join(own, folder), 0o700); err != nil {
				t.Fatal(err)
			}
		}
		ports := []string{}
		// Not all of them can choose free ones. These are below those that connections get, of which these tests need thousands.
		for first := 5000 + mathrand.IntN(9900); len(ports) <= o.ports; first++ {
			ports = append(ports, strconv.Itoa(first))
		}
		args, env := o.run(own, ports, id, secret)
		said := &output{}
		r := &realProcess{t: t, program: o.program, args: args, env: append(env, "HOME="+own, "TMPDIR="+own), port: ports[0], out: said}
		t.Cleanup(r.stop)
		if !r.start() { // perhaps somebody else has a port
			t.Logf("%s has ended: %s", o.program, said)
			continue
		}
		b := &realBucket{t: t, hasVersions: o.program != "garage"}
		b.options = map[string]string{"provider": o.provider, "endpoint": b.passOn(ports[0]), "access_key_id": id, "secret_access_key": secret, "region": o.region}
		options := s3.Options{
			Region: o.region, BaseEndpoint: aws.String("http://" + ownAddress + ports[0]), UsePathStyle: true, Retryer: aws.NopRetryer{},
			Credentials: aws.CredentialsProviderFunc(func(context.Context) (aws.Credentials, error) {
				return aws.Credentials{AccessKeyID: id, SecretAccessKey: secret}, nil
			}),
		}
		b.client = s3.New(options)
		options.Retryer = retry.NewStandard(func(o *retry.StandardOptions) {
			o.MaxAttempts, o.MaxBackoff, o.RateLimiter = 100, 300*time.Millisecond, ratelimit.None
		})
		b.looks = s3.New(options)
		if err := b.make(r, hasLocks); err != nil {
			t.Logf("%s gives nobody a bucket: %v\n%s", o.program, err, said)
			continue
		}
		b.keep(versioning)
		return b
	}
	t.Fatalf("%s has not started", o.program)
	return nil
}

// make makes the bucket as soon as the server can do that. Some listen before. Only a new bucket can have locks.
func (b *realBucket) make(r *realProcess, hasLocks bool) (err error) {
	for deadline := time.Now().Add(time.Minute); time.Now().Before(deadline); {
		if _, err = b.client.ListObjectsV2(b.t.Context(), &s3.ListObjectsV2Input{Bucket: aws.String(s3test.Bucket)}); err == nil {
			return nil
		}
		_, _ = b.client.CreateBucket(b.t.Context(), &s3.CreateBucketInput{Bucket: aws.String(s3test.Bucket), ObjectLockEnabledForBucket: &hasLocks})
		select {
		case <-r.ended: // so it was another server that has answered
			return err
		case <-time.After(50 * time.Millisecond):
		}
	}
	return err
}

// passOn puts a server between the engine and this one, so that a test can do something at a certain request. It returns the
// address.
func (b *realBucket) passOn(port string) string {
	target := &url.URL{Scheme: "http", Host: ownAddress + port}
	proxy := &httputil.ReverseProxy{
		Rewrite: func(r *httputil.ProxyRequest) {
			r.SetURL(target)
			r.Out.Host = r.In.Host // which is a part of the signature
		},
		ErrorLog: log.New(io.Discard, "", 0), // engines that are killed do not wait for an answer
	}
	front := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b.mu.Lock()
		hold := b.hold
		b.mu.Unlock()
		if hold != nil {
			// What the engine has sent arrives also if it ends meanwhile.
			body, err := io.ReadAll(r.Body)
			if err != nil {
				return
			}
			r = r.WithContext(context.WithoutCancel(r.Context()))
			r.Body, w = io.NopCloser(bytes.NewReader(body)), struct{ http.ResponseWriter }{w}
			hold(r)
		}
		proxy.ServeHTTP(w, r)
	}))
	b.t.Cleanup(front.Close)
	return front.URL
}

// at calls a function before each request of the engine is passed on. nil ends that.
func (b *realBucket) at(hold func(*http.Request)) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.hold = hold
}

// keep says whether the bucket keeps versions. Suspended is what comes after a time in which it has kept some.
func (b *realBucket) keep(versioning s3test.Versioning) {
	b.t.Helper()
	for _, status := range []s3test.Versioning{s3test.Enabled, s3test.Suspended} {
		if versioning != status && versioning != s3test.Suspended {
			continue
		}
		if _, err := b.client.PutBucketVersioning(b.t.Context(), &s3.PutBucketVersioningInput{
			Bucket: aws.String(s3test.Bucket), VersioningConfiguration: &types.VersioningConfiguration{Status: types.BucketVersioningStatus(status)},
		}); err != nil {
			b.t.Fatalf("%s: %v", status, err)
		}
	}
}

func (b *realBucket) Put(key, content string) s3test.Version {
	b.t.Helper()
	out, err := b.client.PutObject(b.t.Context(), &s3.PutObjectInput{Bucket: aws.String(s3test.Bucket), Key: &key, Body: strings.NewReader(content)})
	if err != nil {
		b.t.Fatalf("nobody can write %q: %v", key, err)
	}
	return s3test.Version{ID: aws.ToString(out.VersionId), Content: content, ETag: aws.ToString(out.ETag)}
}

// read returns the content of many versions, and nil for each that has gone meanwhile. An empty id is what can be seen.
func (b *realBucket) read(all [][2]string) []*string {
	b.t.Helper()
	contents, next := make([]*string, len(all)), make(chan int)
	var wait sync.WaitGroup
	for range 8 {
		wait.Go(func() {
			for i := range next {
				content, err := b.readOne(all[i][0], all[i][1])
				if err == nil {
					contents[i] = &content
				} else if statusOf(err) != http.StatusNotFound {
					b.t.Errorf("nobody can read %q: %v", all[i], err)
				}
			}
		})
	}
	for i := range all {
		next <- i
	}
	close(next)
	wait.Wait()
	return contents
}

func (b *realBucket) readOne(key, id string) (string, error) {
	in := &s3.GetObjectInput{Bucket: aws.String(s3test.Bucket), Key: &key}
	if id != "" {
		in.VersionId = &id
	}
	out, err := b.looks.GetObject(b.t.Context(), in)
	if err != nil {
		return "", err
	}
	defer out.Body.Close()
	content, err := io.ReadAll(out.Body)
	return string(content), err
}

// statusOf returns the status of an answer that is an error, or 0.
func statusOf(err error) int {
	if answer, ok := errors.AsType[*smithyhttp.ResponseError](err); ok {
		return answer.HTTPStatusCode()
	}
	return 0
}

func (b *realBucket) Objects() map[string]string {
	b.t.Helper()
	var keys [][2]string
	for pages := s3.NewListObjectsV2Paginator(b.looks, &s3.ListObjectsV2Input{Bucket: aws.String(s3test.Bucket)}); pages.HasMorePages(); {
		page, err := pages.NextPage(b.t.Context())
		if err != nil {
			b.t.Fatal(err)
		}
		for _, o := range page.Contents {
			keys = append(keys, [2]string{*o.Key})
		}
	}
	all := map[string]string{}
	for i, content := range b.read(keys) {
		if content != nil {
			all[keys[i][0]] = *content
		}
	}
	return all
}

func (b *realBucket) Versions() map[string][]s3test.Version {
	b.t.Helper()
	all := map[string][]s3test.Version{}
	if !b.hasVersions {
		for key, content := range b.Objects() {
			all[key] = []s3test.Version{{Content: content}}
		}
		return all
	}
	var versions [][2]string
	latest := map[[2]string]bool{}
	for in := (&s3.ListObjectVersionsInput{Bucket: aws.String(s3test.Bucket)}); ; {
		out, err := b.looks.ListObjectVersions(b.t.Context(), in)
		if err != nil {
			b.t.Fatal(err)
		}
		for _, v := range out.DeleteMarkers {
			all[*v.Key] = append(all[*v.Key], s3test.Version{ID: *v.VersionId, IsMarker: true})
			latest[[2]string{*v.Key, *v.VersionId}] = aws.ToBool(v.IsLatest)
		}
		for _, v := range out.Versions {
			versions = append(versions, [2]string{*v.Key, *v.VersionId})
			latest[versions[len(versions)-1]] = aws.ToBool(v.IsLatest)
		}
		if !aws.ToBool(out.IsTruncated) {
			break
		}
		in.KeyMarker, in.VersionIdMarker = out.NextKeyMarker, out.NextVersionIdMarker
	}
	for i, content := range b.read(versions) {
		if key := versions[i][0]; content != nil {
			all[key] = append(all[key], s3test.Version{ID: versions[i][1], Content: *content})
		}
	}
	// The library puts markers and versions into two lists. Only what is on top is known for certain, and no test asks for more.
	for key, own := range all {
		if n := slices.IndexFunc(own, func(v s3test.Version) bool { return latest[[2]string{key, v.ID}] }); n > 0 {
			top := own[n]
			all[key] = slices.Insert(slices.Delete(own, n, n+1), 0, top)
		}
	}
	return all
}

func (b *realBucket) Unfinished() (keys []string) {
	b.t.Helper()
	out, err := b.looks.ListMultipartUploads(b.t.Context(), &s3.ListMultipartUploadsInput{Bucket: aws.String(s3test.Bucket)})
	if err != nil {
		b.t.Fatal(err)
	}
	for _, u := range out.Uploads {
		keys = append(keys, *u.Key)
	}
	return keys
}

// onRealServers runs a test in parts, one for each server that is installed and each kind of bucket there.
func onRealServers(t *testing.T, test func(t *testing.T, kind kindOfBucket)) {
	t.Parallel()
	for name, kind := range map[string]kindOfBucket{
		"MinIO":     {ignores: true, noFolderVersions: true, noNames: []string{"//"}},
		"Versity":   {noNames: []string{"//"}, noTwice: true},
		"SeaweedFS": {noFolderVersions: true, noNames: []string{"//"}},
		"RustFS":    {noFolderVersions: true, noNames: []string{"//", "\n"}},
		"Garage":    {ignores: true},
	} {
		kind.real = name
		kinds := map[string]kindOfBucket{}
		add := func(name string, way wire.Way, change func(*kindOfBucket)) {
			more := kind
			more.name, more.way = name, way
			if change != nil {
				change(&more)
			}
			kinds[name] = more
		}
		add("without versions", wire.WayCopy, nil)
		add("with copies in parts", wire.WayCopy, func(k *kindOfBucket) {
			k.options = map[string]string{"copy_cutoff": "5Mi", "upload_cutoff": "5Mi", "chunk_size": "5Mi"}
		})
		if name != "Garage" { // which knows no versions
			add("with versions", wire.WayVersions, func(k *kindOfBucket) { k.versioning = s3test.Enabled })
			add("with versions that are suspended", wire.WayCopy, func(k *kindOfBucket) { k.versioning, k.hadVersions = s3test.Suspended, true })
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			if _, err := exec.LookPath(objectServers[name].program); err != nil {
				t.Skip(err)
			}
			for name, kind := range kinds {
				t.Run(name, func(t *testing.T) { t.Parallel(); test(t, kind) })
			}
		})
	}
}

// The same as in TestObjectStore, at the servers that nobody has written for these tests.
func TestObjectStoreOnRealServers(t *testing.T) { onRealServers(t, doEverythingInABucket) }

func TestRealObjectStoresAndAnotherConnection(t *testing.T) { onRealServers(t, goInAndOutOfABucket) }

// What is locked stays in the trash, whatever the server says to that, and can be put back.
func TestLockedFilesOnRealServers(t *testing.T) {
	onRealServers(t, func(t *testing.T, kind kindOfBucket) {
		if kind.versioning != s3test.Enabled {
			return // without versions nothing can be locked
		}
		kind.hasLocks = true
		b := kind.on(start(t))
		until := time.Now().AddDate(0, 0, 40)
		if _, err := b.inside.(*realBucket).client.PutObject(t.Context(), &s3.PutObjectInput{
			Bucket: aws.String(s3test.Bucket), Key: aws.String("docs/contract.pdf"), Body: strings.NewReader("signed"),
			ObjectLockMode: types.ObjectLockModeCompliance, ObjectLockRetainUntilDate: &until, ChecksumAlgorithm: types.ChecksumAlgorithmCrc32,
		}); err != nil {
			t.Fatal(err)
		}
		b.put("docs/free.txt")
		things, before := []string{"docs/contract.pdf", "docs/free.txt"}, b.objects()
		b.served(b.remove(b.sources(things...)...), before)
		entries := b.inTrash(things...)
		b.gone(b.erase(entries[1]), entries[1])
		reasons := b.notGone(b.erase(entries[0]), 1, wire.CodeCannotErase)
		if !strings.Contains(reasons[0], until.Local().Format("2 January 2006")) && !strings.Contains(reasons[0], until.UTC().Format("2 January 2006")) {
			t.Errorf("the reason does not say until when: %q", reasons)
		}
		back, err := b.restoreEntries(entries[0].ID)
		if err != nil {
			t.Fatal(err)
		}
		b.served(back.ID, nil)
		b.wantObjects(tree{things[0]: "signed"})
		b.wantTrash(nil)
	})
}

// Folders with more files than one request can delete, and an engine that is killed halfway: first while it copies, and then while
// it deletes. The next one brings everything to its end, although the last requests of the dead one still arrive.
func TestKilledOnRealServers(t *testing.T) {
	onRealServers(t, func(t *testing.T, kind kindOfBucket) {
		if kind.options != nil || kind.versioning == s3test.Suspended {
			return // which is not about the number of files
		}
		for _, operation := range jobs {
			t.Run(string(operation), func(t *testing.T) {
				t.Parallel()
				b := kind.on(start(t))
				b.fillFor(1500)
				j, kills := b.prepareJob(kind, operation), 0
				if operation == wire.OperationMove || kind.way == wire.WayCopy && operation != wire.OperationErase {
					j.killAt(&kills, func(r *http.Request) bool { return r.Header.Get("X-Amz-Copy-Source") != "" }, 750)
				}
				// Where the server ignores conditions, each original goes alone, and otherwise a thousand at once. A marker goes by its id.
				isLarge := func(r *http.Request) bool { return r.Method == http.MethodPost && r.ContentLength > 20_000 }
				if kind.ignores && operation != wire.OperationErase && !(kind.way == wire.WayVersions && operation == wire.OperationRestore) {
					j.killAt(&kills, func(r *http.Request) bool { return r.Method == http.MethodDelete }, 750)
				} else {
					j.killAt(&kills, isLarge, 1)
				}
				b.inside.(*realBucket).at(nil)
				b.launch()
				j.check()
			})
		}
	})
}

// killAt begins with the job, or goes on with it, and kills the engine at a request, counted from 1 on. The server gets that
// one when the next engine is there, unless it is about versions that go by their ids and the server cannot take that twice.
func (j *job) killAt(kills *int, is func(*http.Request) bool, number int32) {
	j.t.Helper()
	reached, dead := make(chan struct{}), make(chan struct{})
	var n atomic.Int32
	j.inside.(*realBucket).at(func(r *http.Request) {
		if is(r) && n.Add(1) == number {
			close(reached)
			<-dead
			if j.kind.noTwice && j.kind.way == wire.WayVersions && (j.operation == wire.OperationRestore || j.operation == wire.OperationErase) {
				panic(http.ErrAbortHandler)
			}
			time.Sleep(time.Second / 2)
		}
	})
	if *kills == 0 {
		j.begin()
	} else {
		j.launch()
	}
	*kills++
	select {
	case <-reached:
	case <-time.After(2 * time.Minute):
		close(dead)
		j.t.Fatalf("after %d requests, still not at number %d: %s", n.Load(), number, summary(j.transfer(http.MethodGet, j.id, "")))
	}
	j.stop(syscall.SIGKILL)
	close(dead)
	j.nothingLost(fmt.Sprintf("after the kill number %d", *kills))
}
