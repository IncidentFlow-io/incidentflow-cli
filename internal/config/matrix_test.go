package config

import (
	"fmt"
	"os"
	"testing"
)

// Every combination of saved profiles, the profile flag, environment variables
// and custom URLs. The rules are stated independently of the implementation:
//
//  1. a stored token only goes to the host that issued it;
//  2. INCIDENTFLOW_TOKEN wins and goes to the resolved host;
//  3. INCIDENTFLOW_API_TOKEN goes to a host only if the caller named the
//     target or the target is production.
func TestCredentialsNeverReachAnotherHost(t *testing.T) {
	const custom = "https://incidentflow.example.test"
	prod, dev := envMap[EnvProd].APIURL, envMap[EnvDev].APIURL
	issued := map[string]string{"stored-prod-token": prod, "stored-dev-token": dev, "stored-custom-token": custom}

	t.Cleanup(func() { _ = SelectProfile("") })
	n, used := 0, map[string]int{}
	for _, def := range []string{"none", "prod", "dev", "logged-out-dev"} {
		for _, flag := range []string{"", "default", "devp", "customp", "emptyp"} {
			for _, envName := range []string{"", EnvProd, EnvDev} {
				for _, envURL := range []string{"", prod, dev, custom, "http://attacker.example"} {
					for _, envToken := range []string{"", "env-token-value"} {
						for _, envKey := range []string{"", "if_pat_env-key"} {
							n++
							name := fmt.Sprintf("default=%s flag=%s env=%s url=%s token=%t key=%t", def, flag, envName, envURL, envToken != "", envKey != "")
							isolate(t)
							save := func(profile string, c *Config, token string) {
								c.profile = profile
								if token != "" {
									c.SetCredentials(token, "", "ws")
								}
								if err := Save(c); err != nil {
									t.Fatal(err)
								}
							}
							switch def {
							case "prod":
								save("default", &Config{Env: EnvProd, APIURL: prod}, "stored-prod-token")
							case "dev":
								save("default", &Config{Env: EnvDev, APIURL: dev}, "stored-dev-token")
							case "logged-out-dev":
								save("default", &Config{Env: EnvDev, APIURL: dev}, "")
							}
							save("devp", &Config{Env: EnvDev, APIURL: dev}, "stored-dev-token")
							save("customp", &Config{Env: EnvCustom, APIURL: custom}, "stored-custom-token")
							save("emptyp", &Config{Env: EnvDev, APIURL: dev}, "")
							for k, v := range map[string]string{"INCIDENTFLOW_ENV": envName, "INCIDENTFLOW_API_URL": envURL, "INCIDENTFLOW_TOKEN": envToken, "INCIDENTFLOW_API_TOKEN": envKey} {
								if v == "" {
									_ = os.Unsetenv(k)
								} else {
									t.Setenv(k, v)
								}
							}
							if err := SelectProfile(flag); err != nil {
								t.Fatal(err)
							}

							cfg, err := Load()
							if err != nil {
								t.Fatalf("%s: %v", name, err)
							}
							if cfg.RequireAuth() != nil {
								continue // nothing is sent
							}
							used[cfg.Token]++
							explicit := flag != "" || envName != "" || envURL != ""
							if envURL != "" && cfg.APIURL != envURL {
								t.Errorf("%s: target %s", name, cfg.APIURL)
							}
							switch {
							case cfg.APIURL == "http://attacker.example":
								t.Errorf("%s: token sent in clear text", name)
							case envToken != "" && cfg.Token != envToken:
								t.Errorf("%s: INCIDENTFLOW_TOKEN must win", name)
							case cfg.Token == envKey && envKey != "" && !explicit && cfg.APIURL != prod:
								t.Errorf("%s: key sent to %s, which nobody named", name, cfg.APIURL)
							case issued[cfg.Token] != "" && issued[cfg.Token] != cfg.APIURL:
								t.Errorf("%s: %s sent to %s", name, cfg.Token, cfg.APIURL)
							}
						}
					}
				}
			}
		}
	}
	// The matrix must exercise every kind of credential.
	if len(used) != 5 {
		t.Errorf("credentials used: %v", used)
	}
	t.Logf("%d combinations", n)
}
