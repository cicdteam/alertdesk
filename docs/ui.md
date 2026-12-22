# User interface

The web UI is served at `/` (not under a sub-path):

- Dashboard (`/`): a tile per cluster with the number of its firing alerts, which leads to them, and its state (NO DATA when its Alertmanager cannot be read, NO HEARTBEAT when its own `heartbeat_alertname` alert stops coming, see [Connecting Alertmanager](alertmanager.md)), firing alerts by app and on the infrastructure, the chronic ones, resolved in 12 h and the noisiest in 24 h; a tile's refresh button polls its cluster's Alertmanagers at once. The bell of a row silences the deployment of its worst alert with its pods, in two silences, or else its one alert for the app or the node (see [Silences](silences.md)); a new deployment name, such as one with a release number, needs a new silence. The most severe and then the newest rows come first; a table shows 15 and the rest on demand, and a long list of what fires over a day starts folded.
- Alerts (`/alerts`): the feed, grouped by rule and app, by rule or not at all, refreshed every 15 s. The filters live in the URL, so a filtered feed can be shared. The list holds still while it is paused, scrolled down or a group is open, and offers the update instead.
- Alert card (`/a/<id>`): what the snapshot found, the Kubernetes snapshot, the graph of the rule, the logs around the start, nearby and earlier alerts, the links and the silences, with buttons to silence, extend or remove; for one of the two silences of a deployment, extend and remove act on both (see [Silences](silences.md)).
- Rules (`/rules`): the alerting rules of every cluster with their state, health and errors, failing rules first; "problems only" keeps the rules that fail or have no severity or runbook.
- Silences (`/silences`): the silences of every source that have not expired, with the ones longer than 30 days (rules switched off) apart. The two silences of a deployment are two rows; removing one removes both.

Links from chat point to `/f/<source>/<fingerprint>?at=<unix seconds>` for one alert and `/f/<source>?label.<name>=<value>` for a group, and open the card or the feed (see [Links from chat](api.md#links-from-chat)). The UI speaks English and Russian, has a light and a dark theme, and works on a phone from 375 px wide.

The UI's fonts, IBM Plex Sans and IBM Plex Mono, are embedded in the binary and licensed under the SIL Open Font License 1.1: see [third_party/ibm-plex](../third_party/ibm-plex/OFL-Sans.txt) ([Mono](../third_party/ibm-plex/OFL-Mono.txt)).

`make web` builds it (see [Building](development.md)). For live reload start the dev stack with `make dev-up`, then run `cd web && npm run dev`: the dev server on localhost:5173 passes `/api` to the dev stack's alertdesk on 127.0.0.1:8080, so you log in as on 8080 (`oncall` or `viewer`, see [Development](development.md#tests-and-the-dev-stack)).
