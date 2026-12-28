# Plan: her şeyi kapsayan, açık kaynak depolama istemcisi

Çalışma adı `filebridge` (değiştirilebilir).
Durum (2026-12-28): Aşama 1 sürüyor. Motor, komut satırı ve web ekranları Linux ile macOS'ta kopyalıyor, taşıyor
(iki bağlantı arasında ve S3 depolarının içinde de), çöpe atıyor, çöpü kalıcı boşaltıyor ve dosya değiştiriyor
(eskisi çöpe gider). Bulut servislerine tarayıcıda oturum açılıyor, rclone ve SSH ayarları içe aktarılıyor, başka
bir SSH sunucusunun arkasındaki sunuculara ulaşılıyor. Linux'ta bir bağlantı komut satırından bu bilgisayarın bir
klasörü olarak bağlanıyor; programlar orada şimdilik yalnız okuyor. Sırada: bunun web ekranları, bağlanan
klasörlere yazma, macOS ve Windows'ta bağlama, şifreli klasörler, eşitleme. Aşama 0'dan File Provider denemesi
duruyor, çünkü Xcode ister.

## Verilen kararlar

- Öncelik kapsam: sağlayıcı, özellik ve platform olarak eksiksiz olmak.
- Hız ikinci planda; projenin ileri aşamasında ele alınacak.
- Açık kaynak olacak.
- Sıfırdan kurulacak; Nimbus ve benzerleri yalnızca örnek, kodları alınmaz.

## "Her şeyi kapsar" ne demek

Beş başlıklı bir kapsam listesi tutulur (`docs/coverage.md`).
Her satır "var / kısmi / yok" diye işaretlenir; sürümlerin ölçütü bu listedir.

### 1. Sağlayıcılar

- rclone'un tüm arka uçları: 50'den fazla sağlayıcı.
- Mountain Duck'ın listesindekilerin hepsi rclone'da var; üç eksik: DRACOON, iRODS, Cryptomator kasaları.
- Bağlantı ekleme ekranı rclone'un yapılandırma API'sinden üretilir.
  Böylece rclone'a eklenen yeni sağlayıcı için uygulamayı güncellemek gerekmez.

### 2. Mountain Duck'ın özellikleri

- Üç bağlantı modu: Online, Smart Synchronization, Integrated.
- Durum rozetleri, çevrimdışı tutma, önbellek sınırı, çakışma yönetimi.
- Etkinlik paneli, son dosyalar, bildirimler, eşitlemeyi duraklatma.
- Yer imleri: etiket, salt okunur, arama, açılışta yeniden bağlanma.
- Finder menüsü: yenile, paylaş, sürümler, bilgi paneli, terminalde aç.
- Dosya kilitleme, sürümler, paylaşım bağlantısı, kasalar, kota gösterimi, kurumsal dağıtım paketleri.

### 3. Aktarım istemcisi özellikleri (Cyberduck tarafı)

- İki panelli gezgin, aktarım sırası, klasör karşılaştırma ve eşitleme.
- Uzak dosyayı yerel düzenleyicide açma; izin ve üst veri düzenleme.
- Yer imi içe aktarma: `~/.ssh/config`, `rclone.conf`, Cyberduck, FileZilla.
- Komut satırı aracı.

### 4. İkisinde de olmayanlar

- Linux sürümü.
- Zamanlanmış eşitleme ve yedek; çalıştırmadan önce önizleme.
- İki sunucu arasında doğrudan aktarım.
- Uygulama kurulu cihazlar arasında aktarım ve cihaz durumu.
- Bağlanan depoyu yerel ağda yeniden paylaşma (Mountain Duck bunu yapamıyor).
- "Bırak-gönder" klasörleri.

### 5. Platformlar

- macOS, Linux, Windows.

## Araştırmadan kalan bulgular

- Mountain Duck kapalı kaynak; Linux sürümü yok; sunucudaki değişikliği dakikada bir yoklayarak görüyor.
- Nimbus (GPL-3.0): rclone + File Provider; yalnızca macOS. Mimarisini örnek alırız, kodunu almayız.
- Fernwerk, cloudreve/desktop, Proton Drive, Nextcloud: File Provider ve Cloud Files örnekleri.
- hollow: tek Go motoruyla üç platformda disk bağlamanın örneği.
- rclone (MIT): aktarım, önbellek, bağlama ve sunma katmanı hazır; her açık kaynak lisansıyla uyumlu.
- File Provider Swift, Xcode ve imzalı derleme ister.
- Go motoru eklentinin içine gömülmez, ayrı süreçte çalışır.
- WinFsp açık kaynak yazılımlara istisna tanıyor; ayrıntısını Windows aşamasında doğrularım.
- macOS'ta arka plan programı için "Yerel Ağ" izni ve kalıcı imza gerekir.

## Mimari

- Motor (Go): gömülü rclone + bizim katman. Üç platformda aynı kod.
- Bizim katman: bağlantı profilleri, aktarım sırası, eşitleme durumu veritabanı, önbellek, değişiklik izleme, zamanlayıcı, yerel API.
- macOS kabuğu (Swift): menü çubuğu uygulaması, File Provider eklentisi, Keychain.
- Ortak ekranlar (React + TypeScript): gezgin, aktarımlar, bağlantılar, ayarlar.
- Linux: aynı motor + FUSE + aynı ekranlar.
- Windows: aynı motor + Cloud Files kabuğu.
- Kimlik doğrulama genel: parola, anahtar dosyası, ssh-agent, OAuth.
- Bağlantılar ve sırlar şifreli tek bir dosyada, dosyanın anahtarı işletim sisteminin kasasında durur. Masaüstü olmayan sunucularda kullanıcı isterse anahtar, sürekli bir uyarıyla, düz bir dosyada durabilir. Sunucu anahtarı ilk bağlantıda onaylatılır.

## Aşamalar

### Aşama 0 — Temel

- Depo, lisans, katkı ve güvenlik belgeleri, otomatik derleme ve test (CI).
- Kapsam listesinin ilk hali.
- Motor iskeleti: gömülü rclone, yerel API, komut satırı.
- Deneme: Swift File Provider eklentisi ayrı süreçteki Go motorundan dosya listeler.
- Bitti sayılır: motor Linux'ta ve macOS'ta derlenir; deneme çalışır.

### Aşama 1 — Bağlantılar, gezgin, aktarım (macOS ve Linux)

- Tüm rclone sağlayıcıları için bağlantı ekleme ekranı.
- Bulut servislerinde başta rclone'un kendi oturum açma akışı kullanılır.
- İki panelli gezgin, kalıcı aktarım sırası, kopya sonrası özet doğrulaması.
- Bağlantı kopunca bekleme, dönünce sürdürme.
- Yer imi içe aktarma: `~/.ssh/config` ve `rclone.conf`.
- Bitti sayılır: her protokol ailesinden bir sunucuyla testler geçer; Mac → PC ve Mac → NAS çalışır.

### Aşama 2 — Disk olarak bağlama (Online modu)

- macOS'ta yerel NFS, Linux'ta FUSE; tüm sağlayıcılar için.
- Okuma önbelleği, yazmayı arkadan gönderme.
- Salt okunur bağlama, açılışta yeniden bağlanma, kota gösterimi.
- Bitti sayılır: Finder'dan ve Linux dosya yöneticisinden günlük kullanım sorunsuz.

### Aşama 3 — File Provider (Integrated modu)

- İstenince inen dosyalar, çevrimdışı tutma, rozetler, Finder menüsü.
- Arka planda yükleme, çakışmada iki sürümü saklama, önbellek sınırı.
- En büyük ve en riskli parça; Mac'te Xcode ile geliştirilir.
- Bitti sayılır: veri kaybı testleri temiz; Mountain Duck Integrated moduyla özellik eşit.

### Aşama 4 — Mountain Duck'ın kalan özellikleri

- Smart Synchronization modu.
- Etkinlik paneli, son dosyalar, bildirimler.
- Paylaşım bağlantısı, sürümler, dosya kilitleme.
- Cryptomator uyumlu kasalar; DRACOON ve iRODS.
- Bulut servisleri için kendi OAuth kayıtlarımız.
- Bitti sayılır: kapsam listesinin 1. ve 2. başlığında "yok" kalmaz.

### Aşama 5 — Aktarım istemcisi ve eşitleme

- Klasör karşılaştırma ve eşitleme.
- Zamanlanmış eşitleme ve yedek; önizlemeli.
- Uzak dosyayı yerel düzenleyicide açma; izin ve üst veri düzenleme.
- Cyberduck ve FileZilla yer imlerini içe aktarma.
- Bitti sayılır: kapsam listesinin 3. başlığında "yok" kalmaz.

### Aşama 6 — Windows

- Cloud Files API kabuğu ve sürücü harfi olarak bağlama.
- Kurulum paketi ve imzalama.

### Aşama 7 — İkisinde de olmayanlar

- İki sunucu arasında doğrudan aktarım.
- Uygulama kurulu cihazlar arasında aktarım ve cihaz durumu.
- Bağlanan depoyu yerel ağda yeniden paylaşma.
- "Bırak-gönder" klasörleri.

### Aşama 8 — Hız (ikinci plan)

- Ölçüm seti ve rakiplerle karşılaştırma: Mountain Duck, Nimbus, `rclone mount`.
- Go'nun SFTP hızının OpenSSH ile karşılaştırılması.
- FTP: motor bir dosyaya bakmak için her seferinde klasörünün listesini istiyor. Çok dosyalı bir klasörde bu, dosya başına uzayan listeler demek. `MLST` bilen sunuculara yalnızca o dosya sorulabilir.
- SSH sunucuları için yardımcı program: anlık değişiklik bildirimi, kaldığı yerden devam, yalnızca değişeni gönderme.
- O zamana kadar kural: belirgin yavaşlık hata sayılır, ama hız için özel iş yapılmaz.

## Açık kaynak düzeni

- Herkese açık depo; `LICENSE`, `CONTRIBUTING`, `SECURITY.md`, sürüm notları.
- CI: Linux'ta Go testleri; macOS derlemesi için macOS koşucuları.
- Sürümler: imzalı ve Apple onaylı DMG, Homebrew; Linux paketleri.
- Başka projeden kod yalnızca lisansı bizimkiyle uyumluysa alınır.

## Veri güvenliği varsayılanları

- Her aktarım özetle doğrulanır; doğrulanmayan dosya "tamam" sayılmaz.
- Çakışmada iki sürüm de saklanır; silinenler önce çöp kutusuna gider.
- Yer imi başına salt okunur ve yalnızca ekleme modu.
- Belirsiz durumda uzaktaki dosya silinmez.
- Yerel API yalnızca `127.0.0.1` üzerinde ve erişim anahtarıyla çalışır.
- Varsayılan olarak hiçbir kullanım verisi toplanmaz.

## Testler

- Go birim testleri.
- Docker'da her protokol ailesi için bir sunucu: OpenSSH, MinIO, WebDAV, Samba, FTP.
- Sağlayıcıların kendisini rclone test ediyor; biz kendi katmanımızı test ederiz.
- Rastgele kesintilerle veri bütünlüğü; Türkçe ve Unicode adlar; harf büyüklüğü çakışmaları.
- File Provider testleri Mac'te.
- İlk gerçek ortam: bir Linux bilgisayar ve bir NAS. Yedeklerin durduğu paylaşımlarda hiçbir şey silinmez.

## Çalışma düzeni

- Özellik dalları, kilometre taşlarında toplu commit, `WORKLOG.md`.
- Go ve arayüz kısmını bu PC'de geliştirebilirim; Swift kısmı Mac'te Xcode ister.
- Herkese açık depoyu, imza sertifikalarını ve hesapları sen açarsın.

## Kararların durumu

- Ad: şimdilik `filebridge`.
- Lisans: sonra karar verilecek. O zamana kadar depoya `LICENSE` konmaz.
- Bekleyenler: Apple Developer Program üyeliği (yıllık 99 $) ve Mac'te Xcode; Finder entegrasyonuna gelince gerekir.
- Motorun ayrıntılı tasarımı `docs/design/engine.md`, özellik listesi `docs/coverage.md` dosyasındadır.

## Kapsam dışı (şimdilik)

- Telefon uygulamaları, ekip yönetimi, kendi bulut servisimiz.

## Kaynaklar

- [Mountain Duck belgeleri](https://docs.mountainduck.io/mountainduck/), [bilinen sorunlar](https://docs.mountainduck.io/mountainduck/issues/), [protokoller](https://docs.mountainduck.io/protocols/)
- [Cyberduck belgeleri](https://docs.cyberduck.io/cyberduck/)
- [Nimbus](https://github.com/CasaVargas/Nimbus), [Fernwerk](https://github.com/thomas-schreck/fernwerk), [cloudreve/desktop](https://github.com/cloudreve/desktop), [hollow](https://github.com/wspl/hollow)
- [rclone arka uçları](https://github.com/rclone/rclone/tree/master/backend), [rclone API](https://rclone.org/rc/), [librclone](https://github.com/rclone/rclone/tree/master/librclone)
- [Apple TN3179](https://developer.apple.com/documentation/technotes/tn3179-understanding-local-network-privacy), [Go eklenti bellek sınırı tartışması](https://developer.apple.com/forums/thread/106377)
- [WinFsp lisansı](https://winfsp.dev/com/), [macFUSE lisans durumu](https://github.com/macfuse/macfuse/wiki/Open-Source-Status)
- [Tailscale: 10 Gb/s](https://tailscale.com/blog/more-throughput), [Go 1.26 sürüm notları](https://go.dev/doc/go1.26)
