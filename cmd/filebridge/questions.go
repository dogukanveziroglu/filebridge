package main

import (
	"cmp"

	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// text is how this program asks a question.
type text struct{ title, help string }

// questions has words for the questions of rclone that are not easy to understand. The key is the name of the question,
// with the provider in front if several ask different things under one name. All other questions are shown as rclone asks
// them, so a new one is no problem.
var questions = map[string]text{
	"config_shared_client_id": {"Use the shared client ID all the same, as long as it works?",
		"Google wants everybody to have a client ID of their own. The one that all users of rclone share is\n" +
			"being switched off. With \"no\", you are asked for your own. The README of filebridge says how to get one."},
	"client_id":                {"Your client ID", ""},
	"client_secret":            {"The client secret that belongs to it", ""},
	"config_change_team_drive": {"Use a shared drive in place of \"My Drive\"?", ""},
	"config_team_drive":        {"Which shared drive?", ""},

	"onedrive/config_type":  {"Which files?", ""},
	"config_driveid":        {"Which drive?", ""},
	"config_driveid_fixed":  {"What is the ID of the drive?", ""},
	"config_siteid":         {"What is the ID of the site?", ""},
	"config_site_url":       {"What is the address of the site?", "For example https://contoso.sharepoint.com/sites/mysite, or only mysite."},
	"config_sharepoint_url": {"Where is the site on its server?", "For example /teams/hr."},
	"config_search_term":    {"What is the site called?", "A part of the name is enough."},
	"config_site":           {"Which site?", ""},

	"config_team_drive_id": {"Which team?", ""},
	"config_workspace":     {"Which workspace?", ""},

	"jottacloud/config_type": {"How do you want to sign in?", ""},
	"config_login_token": {"Enter a personal login token.",
		"You make it in the security settings of your account, for Jottacloud at\nhttps://www.jottacloud.com/web/secure. It works once."},
	"config_traditional":  {"Which service is it?", ""},
	"config_non_standard": {"Use another device or folder than the usual one?", "With \"no\", you get the archive. For the synchronised folders or a backup, answer \"yes\"."},

	"config_username": {"What is your user name or mail address?", ""},
	"config_password": {"What is your password?", "It is used for this sign-in only and not saved."},
	"config_2fa":      {"What is the code for the sign-in in two steps?", ""},
	"iclouddrive/config_2fa": {"What is the code for the sign-in in two steps?",
		"Your Apple devices show it. To get it in a text message, enter sms."},
	"config_2fa_phone": {"Which phone gets the code?", ""},
}

// notices are what somebody has to know before the first sign-in at a provider. For Google Photos, rclone asks for a yes to
// this in the middle, and the engine gives it.
var notices = map[string]string{
	"google photos": "What you upload to Google Photos keeps its full size and counts towards the storage of your account.\n" +
		"Google lets filebridge download only what filebridge has uploaded.",
	"sharefile": "ShareFile sends your browser back over oauth.rclone.org, a server of the rclone project.\n" +
		"That server sees the code of this sign-in.",
}

// wording returns the title and the explanation of a question.
func wording(provider string, q *wire.Question) (title, help string) {
	own, ok := questions[provider+"/"+q.Name]
	if !ok {
		own, ok = questions[q.Name]
	}
	if ok {
		return own.title, own.help
	}
	return cmp.Or(q.Title, q.Name), q.Help
}
