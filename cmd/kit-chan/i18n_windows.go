//go:build windows

package main

var procGetUserDefaultUILanguage = kernel32.NewProc("GetUserDefaultUILanguage")

func detectSystemLanguage() string {
	if procGetUserDefaultUILanguage.Find() != nil {
		return "en"
	}
	r, _, _ := procGetUserDefaultUILanguage.Call()
	return langFromWinLangID(uint16(r))
}
