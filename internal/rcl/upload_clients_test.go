package rcl

import (
	"go/ast"
	"go/parser"
	"go/token"
	"maps"
	"net/http"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	sdk "github.com/dropbox/dropbox-sdk-go-unofficial/v6/dropbox"
	sdkFiles "github.com/dropbox/dropbox-sdk-go-unofficial/v6/dropbox/files"

	"github.com/dogukanveziroglu/filebridge/internal/pace"
	"github.com/dogukanveziroglu/filebridge/internal/policy"

	"github.com/rclone/rclone/backend/archive"
	"github.com/rclone/rclone/backend/azureblob"
	"github.com/rclone/rclone/backend/azurefiles"
	"github.com/rclone/rclone/backend/b2"
	"github.com/rclone/rclone/backend/box"
	"github.com/rclone/rclone/backend/cache"
	"github.com/rclone/rclone/backend/chunker"
	"github.com/rclone/rclone/backend/cloudinary"
	"github.com/rclone/rclone/backend/combine"
	"github.com/rclone/rclone/backend/compress"
	"github.com/rclone/rclone/backend/crypt"
	"github.com/rclone/rclone/backend/doi"
	"github.com/rclone/rclone/backend/dosya"
	"github.com/rclone/rclone/backend/drime"
	"github.com/rclone/rclone/backend/drive"
	"github.com/rclone/rclone/backend/dropbox"
	"github.com/rclone/rclone/backend/fichier"
	"github.com/rclone/rclone/backend/filefabric"
	"github.com/rclone/rclone/backend/filelu"
	"github.com/rclone/rclone/backend/filen"
	"github.com/rclone/rclone/backend/filescom"
	"github.com/rclone/rclone/backend/ftp"
	"github.com/rclone/rclone/backend/gofile"
	"github.com/rclone/rclone/backend/googlecloudstorage"
	"github.com/rclone/rclone/backend/googlephotos"
	"github.com/rclone/rclone/backend/hasher"
	"github.com/rclone/rclone/backend/hdfs"
	"github.com/rclone/rclone/backend/hidrive"
	httpbackend "github.com/rclone/rclone/backend/http"
	"github.com/rclone/rclone/backend/huaweidrive"
	"github.com/rclone/rclone/backend/iclouddrive"
	"github.com/rclone/rclone/backend/imagekit"
	"github.com/rclone/rclone/backend/internetarchive"
	"github.com/rclone/rclone/backend/internxt"
	"github.com/rclone/rclone/backend/jottacloud"
	"github.com/rclone/rclone/backend/kdrive"
	"github.com/rclone/rclone/backend/koofr"
	"github.com/rclone/rclone/backend/linkbox"
	"github.com/rclone/rclone/backend/local"
	"github.com/rclone/rclone/backend/mailru"
	"github.com/rclone/rclone/backend/mega"
	"github.com/rclone/rclone/backend/memory"
	"github.com/rclone/rclone/backend/netstorage"
	"github.com/rclone/rclone/backend/onedrive"
	"github.com/rclone/rclone/backend/opendrive"
	"github.com/rclone/rclone/backend/oracleobjectstorage"
	"github.com/rclone/rclone/backend/pcloud"
	"github.com/rclone/rclone/backend/pikpak"
	"github.com/rclone/rclone/backend/pixeldrain"
	"github.com/rclone/rclone/backend/premiumizeme"
	"github.com/rclone/rclone/backend/protondrive"
	"github.com/rclone/rclone/backend/putio"
	"github.com/rclone/rclone/backend/qingstor"
	"github.com/rclone/rclone/backend/quatrix"
	"github.com/rclone/rclone/backend/s3"
	"github.com/rclone/rclone/backend/seafile"
	"github.com/rclone/rclone/backend/sftp"
	"github.com/rclone/rclone/backend/shade"
	"github.com/rclone/rclone/backend/sharefile"
	"github.com/rclone/rclone/backend/sia"
	"github.com/rclone/rclone/backend/smb"
	"github.com/rclone/rclone/backend/storj"
	"github.com/rclone/rclone/backend/sugarsync"
	"github.com/rclone/rclone/backend/swift"
	"github.com/rclone/rclone/backend/ulozto"
	"github.com/rclone/rclone/backend/union"
	"github.com/rclone/rclone/backend/webdav"
	"github.com/rclone/rclone/backend/yandex"
	"github.com/rclone/rclone/backend/zoho"
	"github.com/rclone/rclone/fs"
)

// backendTypes are all backends of rclone. An alias has none of its own.
var backendTypes = map[string]reflect.Type{
	"archive":              reflect.TypeFor[archive.Fs](),
	"azureblob":            reflect.TypeFor[azureblob.Fs](),
	"azurefiles":           reflect.TypeFor[azurefiles.Fs](),
	"b2":                   reflect.TypeFor[b2.Fs](),
	"box":                  reflect.TypeFor[box.Fs](),
	"cache":                reflect.TypeFor[cache.Fs](),
	"chunker":              reflect.TypeFor[chunker.Fs](),
	"cloudinary":           reflect.TypeFor[cloudinary.Fs](),
	"combine":              reflect.TypeFor[combine.Fs](),
	"compress":             reflect.TypeFor[compress.Fs](),
	"crypt":                reflect.TypeFor[crypt.Fs](),
	"doi":                  reflect.TypeFor[doi.Fs](),
	"dosya":                reflect.TypeFor[dosya.Fs](),
	"drime":                reflect.TypeFor[drime.Fs](),
	"drive":                reflect.TypeFor[drive.Fs](),
	"dropbox":              reflect.TypeFor[dropbox.Fs](),
	"fichier":              reflect.TypeFor[fichier.Fs](),
	"filefabric":           reflect.TypeFor[filefabric.Fs](),
	"filelu":               reflect.TypeFor[filelu.Fs](),
	"filen":                reflect.TypeFor[filen.Fs](),
	"filescom":             reflect.TypeFor[filescom.Fs](),
	"ftp":                  reflect.TypeFor[ftp.Fs](),
	"gofile":               reflect.TypeFor[gofile.Fs](),
	"google cloud storage": reflect.TypeFor[googlecloudstorage.Fs](),
	"google photos":        reflect.TypeFor[googlephotos.Fs](),
	"hasher":               reflect.TypeFor[hasher.Fs](),
	"hdfs":                 reflect.TypeFor[hdfs.Fs](),
	"hidrive":              reflect.TypeFor[hidrive.Fs](),
	"http":                 reflect.TypeFor[httpbackend.Fs](),
	"huaweidrive":          reflect.TypeFor[huaweidrive.Fs](),
	"iclouddrive":          reflect.TypeFor[iclouddrive.Fs](),
	"imagekit":             reflect.TypeFor[imagekit.Fs](),
	"internetarchive":      reflect.TypeFor[internetarchive.Fs](),
	"internxt":             reflect.TypeFor[internxt.Fs](),
	"jottacloud":           reflect.TypeFor[jottacloud.Fs](),
	"kdrive":               reflect.TypeFor[kdrive.Fs](),
	"koofr":                reflect.TypeFor[koofr.Fs](),
	"linkbox":              reflect.TypeFor[linkbox.Fs](),
	"local":                reflect.TypeFor[local.Fs](),
	"mailru":               reflect.TypeFor[mailru.Fs](),
	"mega":                 reflect.TypeFor[mega.Fs](),
	"memory":               reflect.TypeFor[memory.Fs](),
	"netstorage":           reflect.TypeFor[netstorage.Fs](),
	"onedrive":             reflect.TypeFor[onedrive.Fs](),
	"opendrive":            reflect.TypeFor[opendrive.Fs](),
	"oracleobjectstorage":  reflect.TypeFor[oracleobjectstorage.Fs](),
	"pcloud":               reflect.TypeFor[pcloud.Fs](),
	"pikpak":               reflect.TypeFor[pikpak.Fs](),
	"pixeldrain":           reflect.TypeFor[pixeldrain.Fs](),
	"premiumizeme":         reflect.TypeFor[premiumizeme.Fs](),
	"protondrive":          reflect.TypeFor[protondrive.Fs](),
	"putio":                reflect.TypeFor[putio.Fs](),
	"qingstor":             reflect.TypeFor[qingstor.Fs](),
	"quatrix":              reflect.TypeFor[quatrix.Fs](),
	"s3":                   reflect.TypeFor[s3.Fs](),
	"seafile":              reflect.TypeFor[seafile.Fs](),
	"sftp":                 reflect.TypeFor[sftp.Fs](),
	"shade":                reflect.TypeFor[shade.Fs](),
	"sharefile":            reflect.TypeFor[sharefile.Fs](),
	"sia":                  reflect.TypeFor[sia.Fs](),
	"smb":                  reflect.TypeFor[smb.Fs](),
	"storj":                reflect.TypeFor[storj.Fs](),
	"tardigrade":           reflect.TypeFor[storj.Fs](), // its old name
	"sugarsync":            reflect.TypeFor[sugarsync.Fs](),
	"swift":                reflect.TypeFor[swift.Fs](),
	"ulozto":               reflect.TypeFor[ulozto.Fs](),
	"union":                reflect.TypeFor[union.Fs](),
	"webdav":               reflect.TypeFor[webdav.Fs](),
	"yandex":               reflect.TypeFor[yandex.Fs](),
	"zoho":                 reflect.TypeFor[zoho.Fs](),
}

// countWhileRead are the backends that are not in uploadClients, and why. What they send counts while they read the file.
var countWhileRead = map[string][]string{
	"it is on this computer":                {"local", "memory"},
	"it does not use HTTP":                  {"ftp", "hdfs", "sftp", "smb", "storj", "tardigrade"},
	"nothing can be sent there":             {"doi", "http"},
	"it is an object store other than S3":   {"azureblob", "b2", "google cloud storage", "internetarchive", "oracleobjectstorage", "qingstor", "swift"},
	"it makes a client for each upload":     {"pikpak", "shade"},
	"the client belongs to another library": {"azurefiles", "cloudinary", "filen", "filescom", "iclouddrive", "imagekit", "internxt", "mega", "protondrive"},
}

// writable returns a field that belongs to another package as one that can be changed.
func writable(field reflect.Value) reflect.Value {
	return reflect.NewAt(field.Type(), field.Addr().UnsafePointer()).Elem()
}

// putClient puts a client where some fields of a backend lead, and makes what is on the way there. It is false if rclone has no such fields.
func putClient(backend reflect.Value, fields []string, client *http.Client) bool {
	value := backend
	for _, name := range fields {
		for value.Kind() == reflect.Pointer {
			if value.IsNil() {
				writable(value).Set(reflect.New(value.Type().Elem()))
			}
			value = value.Elem()
		}
		if value.Type() == reflect.TypeFor[sdkFiles.ContextClient]() { // that of Dropbox is behind an interface
			writable(value).Set(reflect.ValueOf(sdkFiles.NewContext(sdk.Config{Client: client})))
			return true
		}
		if value = value.FieldByName(name); !value.IsValid() {
			return false
		}
	}
	if value.Type() != reflect.TypeFor[*http.Client]() {
		return false
	}
	writable(value).Set(reflect.ValueOf(client))
	return true
}

// For each backend that the program has: its clients for uploads are found, and nothing else in it is read. Other goroutines write there at the same
// moment, such as those that save the options of another connection, and the race detector says if both meet.
func TestUploadClientsOfEveryBackend(t *testing.T) {
	r := &Runtime{pacer: pace.New()}
	for _, ri := range fs.Registry {
		isKnown := slices.ContainsFunc(append([]string{ri.Name}, ri.Aliases...), func(name string) bool { return backendTypes[name] != nil })
		if isForTests := strings.Contains(ri.Name, "test"); !isKnown && ri.Name != "alias" && ri.Name != onlyAWay && ri.Name != policy.Vault && !isForTests {
			t.Errorf("nobody knows how %q sends files: add it to backendTypes, and to uploadClients if it uses HTTP", ri.Name)
		}
	}
	for provider := range uploadClients {
		if backendTypes[provider] == nil {
			t.Errorf("rclone has no backend %q", provider)
		}
	}
	counted := slices.Concat(slices.Collect(maps.Values(countWhileRead))...)
	for provider := range backendTypes {
		if places := []bool{joiners[provider], uploadClients[provider] != nil, slices.Contains(counted, provider)}; len(slices.DeleteFunc(places, func(is bool) bool { return !is })) != 1 {
			t.Errorf("%s has to be in one of joiners, uploadClients and countWhileRead", provider)
		}
	}
	for provider, typ := range backendTypes {
		t.Run(provider, func(t *testing.T) {
			backend := reflect.New(typ)
			known := []string{"features"} // which everybody reads
			var clients []*http.Client
			for _, fields := range uploadClients[provider] {
				client := &http.Client{}
				if !putClient(backend, fields, client) {
					t.Fatalf("rclone has no client at %v", fields)
				}
				known, clients = append(known, fields[0]), append(clients, client)
			}
			if features := backend.Elem().FieldByName("features"); features.IsValid() {
				writable(features).Set(reflect.ValueOf(&fs.Features{}))
			}
			written := make(chan struct{})
			go func() {
				defer close(written)
				for i := range typ.NumField() {
					if !slices.Contains(known, typ.Field(i).Name) {
						writable(backend.Elem().Field(i)).SetZero()
					}
				}
			}()
			o := &opening{}
			r.paceRequests(o, provider, backend.Interface().(fs.Fs))
			<-written
			for i, client := range clients {
				if _, isPaced := client.Transport.(*pacedRequests); !isPaced {
					t.Errorf("nobody counts what goes through %v", uploadClients[provider][i])
				}
			}
			if hidden := o.sending.isHidden.Load(); hidden != (len(clients) == 0) && !joiners[provider] {
				t.Errorf("isHidden is %v with %d clients", hidden, len(clients))
			}
		})
	}
}

// inBackground is what rclone starts while it makes a backend of uploadClients. NewRenew asks for something while an upload runs, or after hours, and a
// batcher when it has a file. The parts of an upload begin only with that; they are here because this test goes by the names of the functions.
var inBackground = map[string][]string{
	"box": {"oauthutil.NewRenew"}, "dropbox": {"batcher.New", "go in getMetadataForExt"}, "google photos": {"batcher.New"}, "hidrive": {"oauthutil.NewRenew"}, "jottacloud": {"oauthutil.NewRenew"},
	"onedrive": {"oauthutil.NewRenew"}, "pcloud": {"oauthutil.NewRenew"}, "premiumizeme": {"oauthutil.NewRenew"}, "seafile": {"go in NewRenew"}, "sharefile": {"go in Upload", "oauthutil.NewRenew"},
	"webdav": {"go in NewRenew", "odrvcookie.NewRenew"},
}

// putLater are functions that change one of the clients while the backend is in use. What goes through the new one counts from the next file on, see
// Upload.Done.
var putLater = map[string][]string{"drive": {"changeServiceAccountFile"}}

// paceRequests changes the clients of a backend at the end of its opening. That is right only if nobody uses them yet, and if rclone does not put
// others in their place at that moment. Nobody can see that from outside, so this reads the source of rclone.
func TestClientsOfANewBackend(t *testing.T) {
	source := sourceOf(t, filepath.Join(sourceOfRclone(t), "backend"))
	for provider, all := range uploadClients {
		calls, starts := map[string][]string{}, map[string][]string{} // by the function in which they are
		var puts []string
		for name, text := range source {
			if folder, _, _ := strings.Cut(name, "/"); folder != strings.ReplaceAll(provider, " ", "") {
				continue
			}
			file, err := parser.ParseFile(token.NewFileSet(), name, text, 0)
			if err != nil {
				t.Fatal(err)
			}
			for _, d := range file.Decls {
				f, isFunc := d.(*ast.FuncDecl)
				if !isFunc {
					continue
				}
				in := f.Name.Name
				calls[in] = append(calls[in], in)
				ast.Inspect(f, func(n ast.Node) bool {
					switch n := n.(type) {
					case *ast.GoStmt:
						starts[in] = append(starts[in], "go in "+in)
					case *ast.CallExpr:
						switch called := n.Fun.(type) {
						case *ast.Ident:
							calls[in] = append(calls[in], called.Name)
						case *ast.SelectorExpr:
							calls[in] = append(calls[in], called.Sel.Name)
							if on, isName := called.X.(*ast.Ident); isName && (called.Sel.Name == "NewRenew" || on.Name == "batcher") {
								starts[in] = append(starts[in], on.Name+"."+called.Sel.Name)
							}
						}
					case *ast.AssignStmt:
						for _, to := range n.Lhs {
							field, isField := to.(*ast.SelectorExpr)
							if isField && slices.ContainsFunc(all, func(fields []string) bool { return fields[0] == field.Sel.Name }) && !slices.Contains(puts, in) {
								puts = append(puts, in)
							}
						}
					}
					return true
				})
			}
		}
		reached := []string{"NewFs"}
		for i := 0; i < len(reached); i++ {
			for _, next := range calls[reached[i]] {
				if calls[next] != nil && !slices.Contains(reached, next) {
					reached = append(reached, next)
				}
			}
		}
		var begun []string
		for _, in := range reached {
			begun = append(begun, starts[in]...)
		}
		slices.Sort(begun)
		if begun = slices.Compact(begun); len(reached) == 1 || !slices.Equal(begun, inBackground[provider]) {
			t.Errorf("%s: the opening starts %q in the background; does it use a client before the opening has ended?", provider, begun)
		}
		puts = slices.DeleteFunc(puts, func(in string) bool { return in == "NewFs" || in == "newFs" })
		if !slices.Equal(puts, putLater[provider]) {
			t.Errorf("%s: %q put another client into the backend", provider, puts)
		}
	}
}
