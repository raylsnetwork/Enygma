package participant

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"enygma_ceremony/coordinator"
	"enygma_ceremony/internal/termsafe"
)

// githubDevicePage is where GitHub's device flow has a participant enter
// their code.
const githubDevicePage = "https://github.com/login/device"

// githubSignIn signs the participant in to the coordinator's GitHub OAuth
// app on GitHub's device flow, straight with GitHub (Client.GitHub): they
// open GitHub's page in any browser and type the code shown, and this program
// never sees their password. It returns the token GitHub grants, which needs
// no scopes: the coordinator only reads who it belongs to.
//
// The coordinator names the app (checked against Client.GitHubApp, the
// ceremony's, when the program was built with it), and could name one the
// participant once gave more access, whose new tokens carry that access: so
// a token granted with any scope is refused here, before it is sent
// anywhere (audit R-026). So is any but an OAuth app's (gho_): GitHub runs
// the same device flow for a GitHub App, whose tokens (ghu_) carry the
// account permissions the participant granted it, such as writing their
// SSH keys, and say no scope (audit M4).
func (c *Client) githubSignIn(ctx context.Context, clientID string) (string, error) {
	var code struct {
		DeviceCode      string `json:"device_code"`
		UserCode        string `json:"user_code"`
		VerificationURI string `json:"verification_uri"`
		ExpiresIn       int    `json:"expires_in"`
		Interval        int    `json:"interval"`
	}
	if err := c.githubForm(ctx, "/login/device/code", url.Values{"client_id": {clientID}}, &code); err != nil {
		return "", fmt.Errorf("starting GitHub sign-in: %w", err)
	}
	if code.DeviceCode == "" || code.UserCode == "" {
		return "", errors.New("GitHub did not start a sign-in: is the coordinator's OAuth app set up for the device flow?")
	}
	if code.VerificationURI != githubDevicePage {
		return "", fmt.Errorf("the sign-in names the page %q, not GitHub's %s: stopping", printable(code.VerificationURI), githubDevicePage)
	}
	uri, userCode := printable(code.VerificationURI), printable(code.UserCode)
	fmt.Fprintf(c.Out, "\nSign in with GitHub to contribute: open %s and enter the code\n\n    %s\n\n", uri, userCode)
	// Fixed words, never the coordinator's: one code, the app GitHub's page
	// must name, and where the token goes (audit M5, L16, L17). GitHub's page
	// shows an app's name and owner, not its client ID.
	app := "This program was built for no particular app: the coordinator named the one GitHub shows (client ID " +
		printable(clientID) + "). Check its name and owner against the ceremony's announcement"
	if c.GitHubApp != "" {
		app = "The app is the ceremony's, the one this program was given (built in, or -github-app; client ID " + printable(clientID) +
			"): GitHub's page shows its name and owner, which the ceremony's announcement names"
	}
	fmt.Fprintf(c.Out, "This program asks for exactly one GitHub code, this one: enter no other, whoever asks. "+
		"%s. It must ask for nothing beyond your public profile: no repositories, keys or organizations. "+
		"This program checks your account directly with GitHub and sends the sign-in to the coordinator at %s.\n\n", app, printable(c.URL))
	c.event(Event{Stage: StageSignIn, Code: userCode, CodeURL: uri})
	// Whatever pacing comes back, within sane bounds (audit R-054): GitHub
	// asks for 5 s and gives 15 minutes.
	interval := time.Duration(min(max(code.Interval, 1), 60)) * time.Second
	deadline := time.Now().Add(time.Duration(min(max(code.ExpiresIn, 60), 1800)) * time.Second)
	for time.Now().Before(deadline) {
		if err := sleep(ctx, interval); err != nil {
			return "", err
		}
		var grant struct {
			AccessToken string `json:"access_token"`
			Scope       string `json:"scope"`
			Error       string `json:"error"`
		}
		err := c.githubForm(ctx, "/login/oauth/access_token", url.Values{
			"client_id":   {clientID},
			"device_code": {code.DeviceCode},
			"grant_type":  {"urn:ietf:params:oauth:grant-type:device_code"},
		}, &grant)
		if err != nil {
			return "", fmt.Errorf("finishing GitHub sign-in: %w", err)
		}
		switch grant.Error {
		case "":
			if grant.AccessToken == "" {
				return "", errors.New("GitHub granted no token")
			}
			if strings.TrimSpace(grant.Scope) != "" {
				return "", fmt.Errorf("GitHub granted a token with access (%s) this ceremony never asks for, "+
					"so it is not sent to the coordinator: the app it named (%s) is one you gave that access before. "+
					"Check the app at https://github.com/settings/applications", printable(grant.Scope), printable(clientID))
			}
			if !strings.HasPrefix(grant.AccessToken, "gho_") {
				return "", fmt.Errorf("GitHub granted a token of a GitHub App, not of an OAuth app, so it is not sent to the coordinator: "+
					"such a token carries the account permissions you granted the app (%s), which no scope shows. "+
					"Revoke it at https://github.com/settings/apps/authorizations", printable(clientID))
			}
			fmt.Fprintln(c.Out, "Signed in with GitHub.")
			return grant.AccessToken, nil
		case "authorization_pending":
		case "slow_down":
			interval = min(interval+5*time.Second, time.Minute)
		case "access_denied":
			return "", errors.New("the GitHub sign-in was declined")
		case "expired_token":
			return "", errors.New("the GitHub code expired before the sign-in; run this again")
		default:
			return "", fmt.Errorf("GitHub sign-in failed: %s", printable(grant.Error))
		}
	}
	return "", errors.New("the GitHub code expired before the sign-in; run this again")
}

// githubIdentity reads the login and stable account ID before the coordinator
// receives the token. The coordinator cannot select this endpoint.
func (c *Client) githubIdentity(ctx context.Context, token string) (attribution, error) {
	base := c.githubAPI
	if base == "" {
		base = "https://api.github.com"
	}
	ctx, cancel := context.WithTimeout(ctx, callTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, base+"/user", nil)
	if err != nil {
		return attribution{}, err
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Accept", "application/json")
	client := *c.HTTP
	client.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	resp, err := client.Do(req)
	if err != nil {
		return attribution{}, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return attribution{}, fmt.Errorf("GitHub answered %s", termsafe.Status(resp.StatusCode))
	}
	var user struct {
		Login string `json:"login"`
		ID    int64  `json:"id"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 1<<16)).Decode(&user); err != nil {
		return attribution{}, err
	}
	name, err := coordinator.OpenName(user.Login)
	if err != nil || name != user.Login || user.ID <= 0 {
		return attribution{}, errors.New("GitHub returned an invalid account name or ID")
	}
	return attribution{name: name, id: fmt.Sprintf("github:%d", user.ID)}, nil
}

// githubForm posts form to GitHub's path and decodes the JSON reply into v.
func (c *Client) githubForm(ctx context.Context, path string, form url.Values, v any) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, strings.TrimSuffix(c.GitHub, "/")+path, strings.NewReader(form.Encode()))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Accept", "application/json")
	resp, err := c.HTTP.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("GitHub answered %s", termsafe.Status(resp.StatusCode))
	}
	return json.NewDecoder(io.LimitReader(resp.Body, 1<<16)).Decode(v)
}
