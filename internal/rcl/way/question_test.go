package way

import (
	"strings"
	"testing"
)

// The questions are those of PAM and of the modules that people use for a second step, from their source or their documentation, and some that
// are close to a question for the password without being one. A saved password that goes out as a code is a wrong code, and three of them lock
// some accounts.
func TestIsForPassword(t *testing.T) {
	const hidden, open = false, true
	for _, test := range []struct {
		text   string
		echo   bool
		around string
		want   bool
		user   string
	}{
		// OpenSSH with PAM, in some of the languages of Linux-PAM.
		{"Password: ", hidden, "", true, "ada"},
		{"Password for ada@example.org:", hidden, "", true, "ada"},
		{"Password for ada@code-server.example.org:", hidden, "", true, "ada"}, // the name of a server can have any word in it
		{"ada@otp's Password:", hidden, "", true, "ada"},
		{"Passwort: ", hidden, "", true, "ada"},
		{"Mot de passe : ", hidden, "", true, "ada"},
		{"Contraseña: ", hidden, "", true, "ada"},
		{"Adgangskode: ", hidden, "", true, "ada"}, // has "kode" in it
		{"Parola: ", hidden, "", true, "ada"},
		{"Пароль: ", hidden, "", true, "ada"},
		{"パスワード: ", hidden, "", true, "ada"},
		{"密码：", hidden, "", true, "ada"},
		{"Password: ", hidden, "You must accept the code of conduct.", true, "ada"},
		{"New password: ", hidden, "", false, "ada"},
		{"Retype new password: ", hidden, "", false, "ada"},
		{"Current Password: ", hidden, "", false, "ada"},
		{"Your password has expired. Change it now?", hidden, "", false, "ada"},
		// Google Authenticator, also with forward_pass, where both go into one field.
		{"Verification code: ", hidden, "", false, "ada"},
		{"Verification code: ", open, "", false, "ada"},
		{"Password & verification code: ", hidden, "", false, "ada"},
		// Duo.
		{"Duo two-factor login for ada\n\nEnter a passcode or select one of the following options:\n\n 1. Duo Push to XXX-XXX-1234\n\nPasscode or option (1-3): ", open, "", false, "ada"},
		// SSSD, with FreeIPA and FreeOTP.
		{"First Factor: ", hidden, "", true, "ada"},
		{"First Factor (Current Password): ", hidden, "", false, "ada"},
		{"Second Factor: ", hidden, "", false, "ada"},
		{"Second Factor (optional): ", hidden, "", false, "ada"},
		{"Password + Token value: ", hidden, "", false, "ada"},
		{"Enter PIN:", hidden, "", false, "ada"},
		// privacyIDEA, OATH, YubiKey, RSA.
		{"Your OTP: ", hidden, "", false, "ada"},
		{"please enter otp: ", open, "", false, "ada"},
		{"One-time password (OATH) for `ada': ", hidden, "", false, "ada"},
		{"YubiKey for `ada': ", hidden, "", false, "ada"},
		{"Enter PASSCODE: ", hidden, "", false, "ada"},
		{"Password: ", hidden, "Enter the one-time password from your app.", false, "ada"},
		// The same in other languages.
		{"Einmalpasswort: ", hidden, "", false, "ada"},
		{"Bestätigungscode: ", hidden, "", false, "ada"},
		{"Mot de passe à usage unique : ", hidden, "", false, "ada"},
		{"Tek kullanımlık parola: ", hidden, "", false, "ada"},
		{"Одноразовый пароль: ", hidden, "", false, "ada"},
		{"一次性密码：", hidden, "", false, "ada"},
		{"ワンタイムパスワード: ", hidden, "", false, "ada"},
		// Some small servers say nothing at all, and take a password.
		{"", hidden, "", true, "ada"},
		{"", open, "", false, "ada"},
		// Something that others may read is no password, unless the server says nothing else.
		{"Password:", open, "", true, "ada"},
		{"Do you know your password (yes/no)?", open, "", false, "ada"},
		// In doubt, a person sees it.
		{"", hidden, "Enter the number that your phone shows.", false, "ada"},
		{"Response: ", hidden, "Challenge: 481516", false, "ada"},
		{"Magic word: ", hidden, "", false, "ada"},
		// The name of the user can be any word, or have one in it. It says nothing about the question.
		{"factory's Password: ", hidden, "", true, "factory"},
		{"app's Password: ", hidden, "", true, "app"},
		{"Password for Exchange: ", hidden, "", true, "exchange"},
		{"Password for `new': ", hidden, "", true, "new"},
		{"Password & token for ada: ", hidden, "", false, "ada"},
		{"token's Password and token: ", hidden, "", false, "token"},
		{"One-time password for password: ", hidden, "", false, "password"},
		// A password that comes from a device or by a message, or a second one.
		{"Dynamic password: ", hidden, "", false, "ada"},
		{"Enter the password sent to your phone: ", hidden, "", false, "ada"},
		{"Second password: ", hidden, "", false, "ada"},
		{"Password 2: ", hidden, "", false, "ada"},
		{"Zweites Passwort: ", hidden, "", false, "ada"},
		{"Telefonunuza gelen şifre: ", hidden, "", false, "ada"},
		{"Tek seferlik şifre: ", hidden, "", false, "ada"},
		{"Mot de passe temporaire : ", hidden, "", false, "ada"},
		{"Contraseña dinámica: ", hidden, "", false, "ada"},
		{"Временный пароль: ", hidden, "", false, "ada"},
		{"短信密码：", hidden, "", false, "ada"},
		{"令牌口令：", hidden, "", false, "ada"},
		{"Passwort: ", hidden, "Bitte geben Sie das Einmalpasswort ein.", false, "ada"},
		{"Şifre: ", hidden, "Tek kullanımlık şifrenizi girin.", false, "ada"},
		{"密码：", hidden, "请输入一次性密码", false, "ada"},
		{"LinOTP password: ", hidden, "", false, "ada"},
		// Both in one field, and only the text above says so.
		{"Password: ", hidden, "Enter your password followed by the six digits of your card.", false, "ada"},
		{"Password: ", hidden, "Please use your PIN and the code of your token.", false, "ada"},
	} {
		if got := isForPassword(Prompt{Text: test.text, Echo: test.echo}, test.around, test.user); got != test.want {
			t.Errorf("%q (echo %v, after %q): %v, want %v", test.text, test.echo, test.around, got, test.want)
		}
	}
}

// What a server says must not move the cursor of a terminal, change its title or turn the direction of the text.
func TestShown(t *testing.T) {
	for text, want := range map[string]string{
		"Code: ":                              "Code:",
		"\x1b[2J\x1b[31mCode\x1b[0m:":         "Code:",
		"\x1b]0;root@bank\x07Code:":           "Code:",
		"\x1b]8;;https://evil.example\x1b\\x": "x",
		"a\r\nb\tc\x00\x08\u009b":             "a\nb c",
		"safe\u202eedoc\u2066":                "safeedoc",
		"\xff\xfe":                            "\ufffd",
	} {
		if got := shown(text); got != want {
			t.Errorf("%q becomes %q, want %q", text, got, want)
		}
	}
	if long := strings.Repeat("a", 5000) + " Code:"; shown(long) != long {
		t.Error("the end of a long text is gone")
	}
}
