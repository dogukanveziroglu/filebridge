package way

import (
	"context"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode"
)

// Question is what a server wants to know at the sign-in, and only a person can answer. The words are those of the server.
type Question struct {
	// Step is the number of the question. Two of them never have the same one, so an answer cannot get to another question.
	Step int64
	// Name and Instruction are a title and a text, and both can be empty.
	Name, Instruction string
	Prompts           []Prompt // at least one
	Until             time.Time
}

// Prompt is one field of a question.
type Prompt struct {
	Text string
	Echo bool // whether the server allows to show what somebody types
}

// mostPrompts is how many fields one question can have.
const mostPrompts = 10

// A server asks for the password and for a code in the same way, with a text of its own. The saved password must not go to it as a code: that
// is a wrong one, and some servers lock the account after three. So it is sent only as the answer to a question that is certainly about it, and
// every other question is for a person. These are the words for a password in the languages in which PAM asks, and that of SSSD.
var passwordWords = []string{
	"password", "passwd", "passwort", "kennwort", "mot de passe", "contraseña", "contrasenya", "contrasinal", "palavra-passe", "senha", "parola",
	"şifre", "wachtwoord", "hasło", "heslo", "lösenord", "adgangskode", "passord", "salasana", "jelszó", "slaptažodis", "parole", "parool",
	"geslo", "lozinka", "zaporka", "pasahitza", "mật khẩu", "kata sandi", "пароль", "парола", "лозинка", "κωδικός πρόσβασης", "συνθηματικό",
	"パスワード", "密码", "密碼", "口令", "암호", "비밀번호", "كلمة السر", "كلمة المرور", "گذرواژه", "סיסמה", "סיסמא", "first factor",
}

// codeWords say that a question is about something else, or about the password and something else. "Einmalpasswort", "one-time password",
// "Password & verification code" and "New password" all have a word for a password in them.
var codeWords = []string{
	"one-time", "one time", "onetime", "otp", "code", "kód", "código", "codice", "token", "verif", "factor", "two-step", "challenge", "response", "digit",
	"authenticat", "yubikey", "securid", "followed", "current", "retype", "reenter", "again", "confirm", "expire", "change",
	"einmal", "usage unique", "solo uso", "uso único", "única", "monouso", "eenmalig", "tek kullan", "doğrulama", "engang", "engång", "jednoraz", "jednoráz",
	"jednokrat", "descart", "kertakäyt", "egyszer", "одноразов", "еднократ", "一次", "动态", "動態", "验证", "驗證", "ワンタイム", "認証", "일회용", "인증",
	"neue", "nouveau", "nueva", "nuova", "nova", "nieuw", "nowe", "nové", "nytt", "yeni", "нов", "新", "새",
	// One that lasts for a short time, or comes by a message or from a device: "Dynamic password", "Enter the password sent to your phone".
	"dynami", "dinami", "dinámi", "tempor", "динамич", "временн", "geçici", "tek seferlik", "telefon", "gönder", "zweite", "gesendet", "geschickt",
	"deuxième", "envoyé", "segunda", "enviad", "seconda", "inviat", "ikinci", "второй", "отправлен",
	"临时", "臨時", "随机", "隨機", "短信", "簡訊", "手机", "手機", "令牌", "二次", "第二",
}

// shortWords are like codeWords, but other words have them inside, such as "typing".
var shortWords = []string{
	"pin", "2fa", "mfa", "sms", "duo", "push", "new", "old", "app", "kod", "kodu", "kode", "sent", "phone", "mobile", "second", "2nd", "2",
}

// plainWords are those of codeWords that nobody uses for something else. If the server says one of them around a question for a password, it is
// not about the saved one.
var plainWords = []string{
	"one-time", "one time", "onetime", "otp", "passcode", "verification code", "authentication code", "security code", "authenticator", "token", "followed by",
	"einmalpasswort", "einmalkennwort", "usage unique", "solo uso", "uso único", "monouso", "eenmalig", "tek kullan", "tek seferlik", "одноразов",
	"一次性", "动态密码", "動態密碼", "ワンタイム", "일회용",
}

// phoneWords are in a text without a question that says that somebody has to do something at a phone, as that of Duo: "Autopushing login
// request to phone..."
var phoneWords = []string{"push", "your phone", "to phone", "second-factor", "two-factor", "approve ", "touch your"} // but not "approved users"

func has(text string, words []string) bool {
	return slices.ContainsFunc(words, func(word string) bool { return strings.Contains(text, word) })
}

// names are parts of a question that can have any word in them, as in "Password for me@code.example.com:".
var names = regexp.MustCompile(`\S+@\S+`)

// withoutUser takes the name of the user out of a question in small letters, as in "factory's password:" and "password for app:".
func withoutUser(text, user string) string {
	name := regexp.QuoteMeta(strings.ToLower(user))
	if name == "" {
		return text
	}
	return regexp.MustCompile("\\b"+name+"'s\\b|\\bfor [`'\"]?"+name+"\\b").ReplaceAllString(text, " ")
}

// isForPassword reports whether a question is certainly the one for the password of the account, which is that of user.
func isForPassword(p Prompt, around, user string) bool {
	if p.Text == "" && around == "" { // some small servers say nothing at all, and whoever wants a code says so
		return !p.Echo
	}
	rest := withoutUser(names.ReplaceAllString(strings.ToLower(p.Text), " "), user)
	isIt := false
	for _, word := range passwordWords {
		if strings.Contains(rest, word) {
			isIt, rest = true, strings.ReplaceAll(rest, word, " ")
		}
	}
	if p.Echo { // nobody types a password where others can read it, unless the server does not know better
		return isIt && !strings.ContainsFunc(rest, unicode.IsLetter)
	}
	words := strings.FieldsFunc(rest, func(r rune) bool { return !unicode.IsLetter(r) && !unicode.IsDigit(r) })
	isMore := slices.ContainsFunc(words, func(word string) bool { return slices.Contains(shortWords, word) })
	return isIt && !isMore && !has(rest, codeWords) && !has(strings.ToLower(around), plainWords)
}

// escapes are sequences for a terminal, which would leave signs behind when only the control characters are gone.
var escapes = regexp.MustCompile("\x1b(\\[[0-9;?]*[ -/]*[@-~]|\\][^\x07\x1b]*(\x07|\x1b\\\\)?|[@-Z\\\\-_])")

// shown returns a text of a server for people: without what a terminal would do something with or what turns the direction of the text. It can
// still be long, and repeat a secret, so whoever shows it takes the secrets out before anything is cut off.
func shown(text string) string {
	return strings.TrimSpace(strings.Map(func(r rune) rune {
		switch {
		case r == '\n':
			return r
		case r == '\t':
			return ' '
		case unicode.IsControl(r), unicode.Is(unicode.Cf, r):
			return -1
		}
		return r
	}, escapes.ReplaceAllString(strings.ToValidUTF8(text, "�"), "")))
}

type personKey struct{}

// WithPerson returns a context for a sign-in at which somebody is there who can answer. Without it, Open does not even connect to a server
// that is known to ask.
func WithPerson(ctx context.Context) context.Context {
	return context.WithValue(ctx, personKey{}, true)
}

// HasPerson reports whether a context is one of WithPerson.
func HasPerson(ctx context.Context) bool { return ctx.Value(personKey{}) != nil }
