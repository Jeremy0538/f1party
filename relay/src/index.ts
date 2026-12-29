// F1 Party relay: one Durable Object per party code. The host's app sends its MultiViewer world-feed
// position; the relay timestamps it and fans it out to the guests. It also answers clock pings, so every
// app can translate relay timestamps into its own clock, and keeps the member list for the UIs.
//
// Addresses: https://f1party.jeremyklootwijk.nl/… (live) and https://f1party-test.jeremyklootwijk.nl/… (test). The
// old address on jeremyklootwijk.nl itself, which apps up to 1.22 use, is gone (December 2026).
//
// Pass-through: this relay should almost never need a change. New party features go in the app, over fields the
// relay forwards without looking at them: anything in "state" (host to guests), "x" in "report" (a guest to
// everyone, kept while connected) and "msg" (anyone to anyone, not kept). Only what must be checked or kept secret
// belongs here: who someone is, who hosts, team ownership, webhooks and limits.
//
//   GET /ws?room=CODE&role=host|guest&name=NAME#ID   (WebSocket; headers X-F1P-Id and X-F1P-Secret make
//        the member id checked: the relay then sets it itself and marks the member v:true)
//   Who may host: the first host of a party, that same app again (its checked id), the member the host hands the
//   party to (state.newHost), or anyone once the host has been gone for 15 s. Others get {t:"error"} and close
//   4003. Joins that find no party are counted per IP (wrong codes); too many and the IP waits a few minutes.
//   GET /health
//   GET /join/CODE   (a page that opens f1party://join/CODE: the clickable link in Discord invites)
//   POST /post       (group Discord invites: {key, kind, ...}; see postToDiscord)
//   POST /plan/rsvp {id, secret, owner, plan, answer} -> {ok}   (plans ride on /people: plans in, plans out)
//   POST /team/create {name, webhook} -> {key, name}   POST /team/info {key} -> {name}
//   POST /group/invite {key} -> {url}   GET /group/TOKEN (page)   POST /group/redeem {token, id} -> {key}
//   POST /team/rename|leave|invitefriend|kick {id, secret, key, ...}  (kick: the owner removes {member})
//   POST /friend/ask|accept|decline {id, secret, name, to}   friend requests between teammates
//   POST /friend/remove {id, secret, name, to}   unfriend: gone on both sides
//   GET  /people/ws (WebSocket, headers X-F1P-Id and X-F1P-Secret)   push line: {"t":"poke"} = check in now
//   POST /me/pic {id, secret, pic}   POST /team/logo {id, secret, key, logo}   (a small image as a
//        data URL, "" removes it)   GET /pic/u/UID  GET /pic/t/TEAMID   (the image; ?v= for caching)
//
// Messages (JSON):
//   any   -> relay  {t:"ping", c}                        relay -> same  {t:"pong", c, s}
//   host  -> relay  {t:"state", ...feed state}          relay -> guests {t:"state", ..., s}  (s = relay ms)
//   guest -> relay  {t:"report", drift, status}         relay -> all    {t:"members", members:[...]} (at = report time)
//                   (report may carry x: any JSON up to 1024 characters; it comes back as x in members)
//   any   -> relay  {t:"msg", k, d, to?}   relay -> those members {t:"msg", k, d, from, v, role}   (k: kind; d: any
//                   JSON; to: "host", "guests" or a member id, else everyone but the sender)
//   relay -> all    {t:"host", online}                   relay -> socket {t:"error", message} then close

import { DurableObject } from "cloudflare:workers";

export interface Env {
	ROOMS: DurableObjectNamespace<Room>;
	SKIP_WEBHOOK_CHECK?: string; // local tests only (wrangler dev --var SKIP_WEBHOOK_CHECK:1), never set live
	SKIP_LIMITS?: string; // local tests only (--var SKIP_LIMITS:1): no cap on new teams per day; never set live
}

const CODE_RE = /^[A-Z0-9]{4,8}$/;

export default {
	async fetch(req: Request, env: Env): Promise<Response> {
		const url = new URL(req.url);
		const path = url.pathname;
		const base = url.origin; // links this relay hands out point back to itself
		if (path === "/" && req.method === "GET") return Response.redirect("https://github.com/Jeremy0538/f1party", 302);
		if (path === "/health") return new Response("ok");
		const join = path.match(/^\/join\/([A-Za-z0-9]{4,8})$/);
		if (join) return joinPage(join[1].toUpperCase());
		if (path === "/post" && req.method === "POST") return postToDiscord(req, env, base);
		if (req.method === "POST") {
			switch (path) {
				case "/people": return people(req, env);
				case "/team/create": return teamCreate(req, env);
				case "/team/info": return teamInfo(req, env);
				case "/team/rename": return teamAction(req, env, "teamRename");
				case "/team/leave": return teamAction(req, env, "teamLeave");
				case "/team/invitefriend": return teamAction(req, env, "teamInviteFriend");
				case "/team/kick": return teamAction(req, env, "teamKick");
				case "/team/logo": return teamAction(req, env, "teamLogo");
				case "/me/pic": return setPic(req, env);
				case "/friend/link": return friendLink(req, env, base);
				case "/friend/redeem": return friendRedeem(req, env);
				case "/friend/ask": return friendOp(req, env, "friendAsk");
				case "/friend/accept": return friendOp(req, env, "friendAccept");
				case "/friend/decline": return friendOp(req, env, "friendDecline");
				case "/friend/remove": return friendOp(req, env, "unfriend");
				case "/invite/send": return sendInvites(req, env);
				case "/plan/rsvp": return planRsvp(req, env);
			}
		}
		if (path === "/group/invite" && req.method === "POST") return groupInvite(req, env, base);
		if (path === "/group/redeem" && req.method === "POST") return groupRedeem(req, env);
		const groupLink = path.match(/^\/group\/([A-Za-z0-9]{12,32})$/);
		if (groupLink) return groupPage(groupLink[1]);
		const pic = path.match(/^\/pic\/(u|t)\/([A-Za-z0-9]{8,12})$/);
		if (pic && req.method === "GET") return getPic(env, pic[1], pic[2], url.searchParams.has("v"));
		const friendLinkPath = path.match(/^\/friend\/([A-Za-z0-9]{12,32})$/);
		if (friendLinkPath) return friendPage(friendLinkPath[1]);
		if (path === "/people/ws") return peopleSocket(req, env);
		if (path !== "/ws") return new Response("Not found", { status: 404 });
		if (req.headers.get("Upgrade") !== "websocket") return new Response("Expected WebSocket", { status: 426 });
		const room = (url.searchParams.get("room") || "").toUpperCase();
		if (!CODE_RE.test(room)) return new Response("Bad party code", { status: 400 });
		// the member id is only trusted when the app proves it with its secret (like the push line)
		const fwd = new Request(req);
		fwd.headers.delete("x-f1p-verified");
		const uid = req.headers.get("x-f1p-id") || "", secret = req.headers.get("x-f1p-secret") || "";
		fwd.headers.delete("x-f1p-secret");
		if (/^[0-9a-f]{12}$/.test(uid) && secret.length >= 20) {
			const ok = await groupRoom(env).fetch("https://room/internal/verify", { method: "POST", body: JSON.stringify({ uid, secret }) });
			if (ok.ok) fwd.headers.set("x-f1p-verified", uid);
		}
		return env.ROOMS.get(env.ROOMS.idFromName(room)).fetch(fwd);
	},
};

type Attachment = { role: "host" | "guest"; name: string; drift?: number; at?: number; status?: string; people?: string; id?: string; v?: boolean; x?: unknown };
// who hosts this party: the host's member id, whether it was checked, when the host went away, and the member
// the host is handing the party to
type HostRec = { id: string; v: boolean; offAt?: number; handover?: string; handoverV?: boolean };

// noCtl: no control characters in names and statuses other apps show.
const noCtl = (s: string) => s.replace(/[\u0000-\u001f\u007f-\u009f\u2028\u2029]/g, "");

export class Room extends DurableObject<Env> {
	// messages per connection in the current 10 s (in memory: a woken object simply starts counting again)
	private rates = new WeakMap<WebSocket, { from: number; n: number }>();
	async fetch(req: Request): Promise<Response> {
		const url = new URL(req.url);
		if (url.pathname === "/internal/group") return this.people(await req.json());
		if (url.pathname === "/internal/allow") return this.allowPost(url.searchParams.get("kind") || "", url.searchParams.get("needHost") === "1");
		if (url.pathname === "/internal/peoplews") return this.peopleSocket(req);
		if (url.pathname === "/internal/verify") return this.verify(await req.json());
		if (url.pathname === "/internal/probe") return this.probe(url.searchParams.get("ip") || "?", url.searchParams.get("code") || "", url.searchParams.get("miss") === "1");
		const role = url.searchParams.get("role") === "host" ? "host" : "guest";
		const verified = req.headers.get("x-f1p-verified") || "";
		const raw = url.searchParams.get("name") || "Guest";
		const cut = raw.lastIndexOf("#");
		const name = noCtl(cut >= 0 ? raw.slice(0, cut) : raw).slice(0, 24) || "Guest";
		let id = verified;
		if (!id && cut >= 0 && /^[0-9a-z]{4,16}$/.test(raw.slice(cut + 1))) id = raw.slice(cut + 1);
		const pair = new WebSocketPair();
		const [client, server] = Object.values(pair);
		const refuse = (message: string, code: number) => {
			server.accept();
			server.send(JSON.stringify({ t: "error", message }));
			server.close(code, message.slice(0, 100));
			return new Response(null, { status: 101, webSocket: client });
		};
		const others = this.ctx.getWebSockets().map((ws) => ws.deserializeAttachment() as Attachment).filter((a) => a && !a.people);
		let host = await this.ctx.storage.get<HostRec>("host");
		const now = Date.now();
		// an unchecked id may not be one a checked member uses (no showing up as someone else)
		if (!verified && id && (others.some((a) => a.v && a.id === id) || (host?.v && host.id === id))) id = "";

		// wrong codes: a join that finds no party (nobody in it, no host for a day) counts against the IP
		const empty = others.length === 0 && (!host || (host.offAt !== undefined && now - host.offAt > 86400_000));
		const ip = req.headers.get("cf-connecting-ip") || "?";
		const globalRoom = this.env.ROOMS.get(this.env.ROOMS.idFromName("__global"));
		const probe = (miss: boolean) => globalRoom.fetch(`https://room/internal/probe?ip=${encodeURIComponent(ip)}&code=${encodeURIComponent(url.searchParams.get("room") || "")}&miss=${miss ? 1 : 0}`);
		// (as host too: opening an empty room counts, or codes could be tried as a "host" without limit)
		if ((await probe(empty)).status === 429)
			return refuse("Too many wrong party codes. Wait a few minutes and check the code.", 4004);

		if (role === "host") {
			const hostOnline = this.ctx.getWebSockets("host").length > 0;
			const gone = !hostOnline && host?.offAt !== undefined && now - host.offAt >= 15_000;
			const same = !!host && !!id && id === host.id && (!!verified || !host.v);
			const handedTo = !!host?.handover && !!id && id === host.handover && (!host.handoverV || !!verified);
			if (host && !empty && !same && !handedTo && !gone) {
				await probe(true);
				return refuse("Someone else is hosting this party. Join it as a guest.", 4003);
			}
			host = { id, v: !!verified };
			await this.ctx.storage.put("host", host);
			// A party has one host; a new host connection (a reconnect, or a handover) replaces the old one.
			for (const ws of this.ctx.getWebSockets("host")) ws.close(4001, "Replaced by a new host connection");
		} else if (this.ctx.getWebSockets().length >= 50) {
			return refuse("This party is full", 4002);
		}
		this.ctx.acceptWebSocket(server, [role]);
		server.serializeAttachment({ role, name, id, v: !!verified } satisfies Attachment);

		const last = await this.ctx.storage.get<object>("state");
		const hostOnline = this.ctx.getWebSockets("host").length > 0;
		if (role === "guest") {
			server.send(JSON.stringify({ t: "host", online: hostOnline }));
			if (last && hostOnline) server.send(JSON.stringify(last));
		} else {
			this.broadcast({ t: "host", online: true }, "guest");
		}
		this.sendMembers();
		return new Response(null, { status: 101, webSocket: client });
	}

	// An app's push line (in the "__group" object): it says nothing itself; when something changes for that
	// app (a friend request or its answer, an invite, a team change, a friend's status) it gets {"t":"poke"} and
	// checks in right away instead of at its next 30-second check-in. "ping" is answered without waking the object.
	private async peopleSocket(req: Request): Promise<Response> {
		const uid = req.headers.get("x-f1p-id") || "", secret = req.headers.get("x-f1p-secret") || "";
		const u = /^[0-9a-f]{12}$/.test(uid) && secret.length >= 20 ? await this.ctx.storage.get<User>("u:" + uid) : undefined;
		if (!u || !sameKey(await sha256(secret), u.secret)) return new Response("Unknown app", { status: 403 });
		const old = this.ctx.getWebSockets("p:" + uid);
		if (old.length >= 3) for (const ws of old.slice(0, old.length - 2)) try { ws.close(4001, "replaced"); } catch {}
		const pair = new WebSocketPair();
		const [client, server] = Object.values(pair);
		this.ctx.acceptWebSocket(server, ["p:" + uid]);
		server.serializeAttachment({ role: "guest", name: "", people: uid } satisfies Attachment);
		this.ctx.setWebSocketAutoResponse(new WebSocketRequestResponsePair("ping", "pong"));
		return new Response(null, { status: 101, webSocket: client });
	}

	// poke: tell these apps (their push lines) to check in now.
	private poke(ids: Iterable<string>) {
		for (const id of new Set(ids)) for (const ws of this.ctx.getWebSockets("p:" + id)) try { ws.send('{"t":"poke"}'); } catch {}
	}

	async webSocketMessage(ws: WebSocket, raw: string | ArrayBuffer) {
		if ((ws.deserializeAttachment() as Attachment)?.people) return; // push lines only listen
		if (typeof raw !== "string" || raw.length > 4096) return;
		// at most 40 messages per 10 s per connection (an app sends a few a second at most); far more closes it
		const now = Date.now(), r = this.rates.get(ws) || { from: now, n: 0 };
		if (now - r.from > 10_000) { r.from = now; r.n = 0; }
		r.n++;
		this.rates.set(ws, r);
		if (r.n > 200) { try { ws.close(4008, "Too many messages"); } catch {} return; }
		if (r.n > 40) return;
		let msg: any;
		try { msg = JSON.parse(raw); } catch { return; }
		const me = ws.deserializeAttachment() as Attachment;
		switch (msg.t) {
			case "ping":
				ws.send(JSON.stringify({ t: "pong", c: msg.c, s: Date.now() }));
				break;
			case "state": {
				if (me.role !== "host") return;
				const out = { ...msg, t: "state", s: Date.now() };
				const to = typeof msg.newHost === "string" && /^[0-9a-z]{4,16}$/.test(msg.newHost) ? msg.newHost : undefined;
				const h = await this.ctx.storage.get<HostRec>("host");
				// the member it goes to was checked (or isn't here as an unchecked one): only they can take it
				const toV = !!to && !this.ctx.getWebSockets("guest").some((g) => { const a = g.deserializeAttachment() as Attachment; return a?.id === to && !a.v; });
				if (h && (h.handover !== to || !!h.handoverV !== toV)) { h.handover = to; h.handoverV = to ? toV : undefined; await this.ctx.storage.put("host", h); }
				await this.ctx.storage.put("state", out);
				this.broadcast(out, "guest");
				break;
			}
			case "report":
				if (me.role !== "guest") return;
				// a real number of seconds (#22) and when it came, so everyone can tell an old one (#25)
				me.drift = typeof msg.drift === "number" && Number.isFinite(msg.drift) && Math.abs(msg.drift) < 86400 ? msg.drift : undefined;
				me.at = Date.now();
				me.status = typeof msg.status === "string" ? noCtl(msg.status).slice(0, 64) : undefined;
				// the app's own business (see Pass-through); serializeAttachment holds 2 KB at most
				me.x = msg.x !== undefined && new TextEncoder().encode(JSON.stringify(msg.x)).length <= 1024 ? msg.x : undefined;
				ws.serializeAttachment(me);
				this.sendMembers();
				break;
			case "msg": {
				if (typeof msg.k !== "string" || !/^[a-z0-9.-]{1,32}$/.test(msg.k)) return;
				const out = JSON.stringify({ t: "msg", k: msg.k, d: msg.d, from: me.id || undefined, v: me.v || undefined, role: me.role });
				for (const other of this.ctx.getWebSockets()) {
					const a = other.deserializeAttachment() as Attachment;
					if (other === ws || !a || a.people) continue;
					if (msg.to === "host" ? a.role !== "host" : msg.to === "guests" ? a.role !== "guest" : msg.to !== undefined && a.id !== msg.to) continue;
					try { other.send(out); } catch {}
				}
				break;
			}
		}
	}

	async webSocketClose(ws: WebSocket, code: number) {
		const me = ws.deserializeAttachment() as Attachment;
		try { ws.close(code === 1005 ? 1000 : code, "bye"); } catch {}
		if (me?.people) return; // a push line, not someone in a party
		if (me.role === "host" && this.ctx.getWebSockets("host").filter((w) => w !== ws).length === 0) {
			this.broadcast({ t: "host", online: false }, "guest");
			const h = await this.ctx.storage.get<HostRec>("host");
			if (h) { h.offAt = Date.now(); await this.ctx.storage.put("host", h); }
		}
		this.sendMembers(ws);
		// the last one left: in a day (and a bit) the party counts as gone and its records are removed
		if (this.ctx.getWebSockets().filter((w) => w !== ws).length === 0) await this.ctx.storage.setAlarm(Date.now() + 86400_000 + 600_000);
	}

	// "__group" and "__global" sweep their own expired records once a day.
	private async sweepSoon() {
		if (!(await this.ctx.storage.get("sweeper"))) await this.ctx.storage.put("sweeper", true);
		if ((await this.ctx.storage.getAlarm()) === null) await this.ctx.storage.setAlarm(Date.now() + 86400_000);
	}

	// Alarm: a party room nobody came back to is removed; "__group"/"__global" drop expired links, used-up
	// counters and old wrong-code records (everything else, like people and teams, stays).
	async alarm() {
		const st = this.ctx.storage, now = Date.now();
		if (!(await st.get("sweeper"))) {
			if (this.ctx.getWebSockets().length > 0) return;
			const h = await st.get<HostRec>("host");
			if (h && (h.offAt === undefined || now - h.offAt < 86400_000)) { await st.setAlarm((h.offAt ?? now) + 86400_000 + 600_000); return; }
			await st.deleteAll();
			return;
		}
		const gone: string[] = [];
		for (const [k, v] of await st.list()) {
			if ((k.startsWith("t:") || k.startsWith("fl:")) && (v as any)?.exp < now) gone.push(k);
			else if (k.startsWith("probe:") && Object.values((v as Record<string, number>) || {}).every((t) => now - t >= 600_000)) gone.push(k);
			else if (Array.isArray(v) && v.length > 0 && v.every((t) => typeof t === "number" && now - t > 86400_000)) gone.push(k); // a counter (cap) none of which counts any more
		}
		for (let i = 0; i < gone.length; i += 128) await st.delete(gone.slice(i, i + 128));
		await st.setAlarm(now + 86400_000);
	}

	async webSocketError(ws: WebSocket) {
		await this.webSocketClose(ws, 1011);
	}

	// (in "__group") an app's id + secret: is this app who it says it is?
	private async verify(cmd: any): Promise<Response> {
		const u = /^[0-9a-f]{12}$/.test(cmd?.uid || "") && typeof cmd?.secret === "string" ? await this.ctx.storage.get<User>("u:" + cmd.uid) : undefined;
		return u && sameKey(await sha256(cmd.secret), u.secret) ? new Response("ok") : new Response("no", { status: 403 });
	}

	// (in "__global") party codes tried per IP: more than 8 different codes that found no party in 10 minutes
	// and the IP waits (429) until the oldest wrong one is 10 minutes old.
	private async probe(ip: string, code: string, miss: boolean): Promise<Response> {
		await this.sweepSoon();
		const now = Date.now(), key = "probe:" + ip;
		const tried = Object.fromEntries(Object.entries((await this.ctx.storage.get<Record<string, number>>(key)) || {}).filter(([, t]) => now - t < 600_000));
		if (Object.keys(tried).length >= 8 && !(code in tried)) return new Response("wait", { status: 429 });
		if (miss) {
			tried[code] = now;
			await this.ctx.storage.put(key, tried);
		}
		return new Response("ok");
	}

	// Group Discord posts: at most one of each kind per party every few minutes; an invite only while the
	// party's host is connected. The "__global" room caps all group posts together.
	private async allowPost(kind: string, needHost: boolean): Promise<Response> {
		if (needHost && this.ctx.getWebSockets("host").length === 0) return new Response("This party isn't running", { status: 409 });
		const now = Date.now();
		if (kind === "global") {
			const recent = ((await this.ctx.storage.get<number[]>("posts")) || []).filter((t) => now - t < 3600_000);
			if (recent.length >= 30) return new Response("Too many Discord posts this hour, try again later", { status: 429 });
			recent.push(now);
			await this.ctx.storage.put("posts", recent);
			return new Response("ok");
		}
		const last = (await this.ctx.storage.get<number>("posted:" + kind)) || 0;
		if (now - last < 120_000) return new Response("Already posted to Discord a moment ago", { status: 429 });
		await this.ctx.storage.put("posted:" + kind, now);
		return new Response("ok");
	}

	// People, teams and links, all in the one "__group" object (a friend group's worth of data):
	//   u:<uid>     {secret (sha256), name, status, seen, friends[], teams[]}   the app's fixed id + its secret
	//   team:<id>   {name, webhook, key, created, owner, members{uid: seen}, banned{uid: when}}
	//   t:<token>   team link {team, exp, uses}      fl:<token> friend link {from, exp, uses}
	//   inbox:<uid> [events]  friend made, party invite, team invite; handed over on the next presence call
	//   fq:<to>:<from> <when>  a friend request to a teammate, until it's accepted or declined (30 days)
	//   pic:u:<uid>, pic:t:<team>  {data} a profile picture / team logo (data URL); u.pic / team.logo hold its version
	//   plans:<uid> [PlanRec]  that app's planned parties with the answers (RSVP) of friends and teammates
	// Caps keep keys and links from being guessed or farmed.
	private async people(cmd: any): Promise<Response> {
		const now = Date.now();
		const st = this.ctx.storage;
		await this.sweepSoon();
		const cap = async (name: string, max: number, windowMs: number) => {
			const recent = ((await st.get<number[]>(name)) || []).filter((t) => now - t < windowMs);
			if (recent.length >= max) return false;
			recent.push(now);
			await st.put(name, recent);
			return true;
		};
		const abc = "ABCDEFGHJKLMNPQRSTUVWXYZabcdefghijkmnpqrstuvwxyz23456789";
		const random = (n: number) => Array.from(crypto.getRandomValues(new Uint8Array(n)), (b) => abc[b % abc.length]).join("");
		const err = (msg: string, status = 400) => new Response(msg, { status });

		// The app's id + secret: the first call claims the id, later calls must bring the same secret.
		let me: User | undefined;
		const auth = async (): Promise<Response | null> => {
			if (!/^[0-9a-f]{12}$/.test(cmd.uid || "") || typeof cmd.secret !== "string" || cmd.secret.length < 20) return err("Bad request");
			const hash = await sha256(cmd.secret);
			me = await st.get<User>("u:" + cmd.uid);
			if (!me) {
				if (!(await cap("newusers", 200, 86400_000))) return err("Too many new users today", 429);
				me = { secret: hash, name: cmd.name || "Someone", seen: now, friends: [], teams: [] };
				await st.put("u:" + cmd.uid, me);
			} else if (!sameKey(hash, me.secret)) return err("This app's id belongs to someone else", 403);
			if (cmd.name) me.name = cmd.name;
			return null;
		};
		const saveMe = () => st.put("u:" + cmd.uid, me);
		const inbox = async (to: string, ev: object) => {
			const list = ((await st.get<object[]>("inbox:" + to)) || []).slice(-19);
			list.push({ ...ev, at: now });
			await st.put("inbox:" + to, list);
			this.poke([to]);
		};
		// who sees this app: its mutual friends and everyone in its teams
		const watchers = async (uid: string, u: User) => {
			const out: string[] = [];
			for (const f of u.friends) if ((await st.get<User>("u:" + f))?.friends.includes(uid)) out.push(f);
			for (const tid of u.teams) out.push(...Object.keys((await st.get<TeamRec>("team:" + tid))?.members || {}));
			return out.filter((id) => id !== uid);
		};
		const teamPeople = async (tid: string, skip?: string) =>
			Object.keys((await st.get<TeamRec>("team:" + tid))?.members || {}).filter((id) => id !== skip);
		const user = (id: string) => st.get<User>("u:" + id);
		const mutual = async (a: User, aid: string, bid: string) => a.friends.includes(bid) && !!(await user(bid))?.friends.includes(aid);
		// both still members (the caller's own list can lag behind a removal until its next check-in)
		const sharesTeam = async (a: User, aid: string, bid: string) => {
			for (const tid of a.teams) {
				const t = await st.get<TeamRec>("team:" + tid);
				if (t?.members?.[aid] !== undefined && t.members[bid] !== undefined) return true;
			}
			return false;
		};
		const teamLink = async (team: string, uses: number) => {
			const token = random(16);
			await st.put("t:" + token, { team, exp: now + 7 * 86400_000, uses });
			return token;
		};

		switch (cmd.op) {
			case "picGet": { // public: a picture by owner, for the apps that show it
				const p = await st.get<{ data: string }>(`pic:${cmd.kind}:${cmd.id}`);
				return p ? Response.json(p) : err("No picture", 404);
			}
			case "teamGet": {
				const t = await st.get("team:" + cmd.team);
				return t ? Response.json(t) : err("No such team", 404);
			}
			case "create": { // team link, for someone the worker checked has the team key
				if (!(await cap("created:" + cmd.team, 20, 86400_000))) return err("Too many team links today", 429);
				return Response.json({ token: await teamLink(cmd.team, 5) });
			}
			case "redeem": { // team link -> team id (a new link lets someone the owner removed back in)
				if (!cmd.token) break;
				if (!(await cap("tries", 60, 3600_000))) return err("Too many tries, try again later", 429);
				const t = await st.get<{ team?: string; exp: number; uses: number }>("t:" + cmd.token);
				if (!t || !t.team || t.exp < now || t.uses <= 0) {
					if (t) await st.delete("t:" + cmd.token);
					return err("This team link has expired. Ask for a new one.", 410);
				}
				t.uses--;
				if (t.uses > 0) await st.put("t:" + cmd.token, t);
				else await st.delete("t:" + cmd.token);
				if (/^[0-9a-f]{12}$/.test(cmd.uid || "")) {
					const team = await st.get<TeamRec>("team:" + t.team);
					if (team?.banned?.[cmd.uid] !== undefined) { delete team.banned[cmd.uid]; await st.put("team:" + t.team, team); }
				}
				return Response.json({ team: t.team });
			}
		}

		if (cmd.op === "teamCreate") { // 1.3.0 apps send no id: such a team has no owner (nobody can rename it)
			if (cmd.uid) { const d = await auth(); if (d) return d; }
			if (!this.env.SKIP_LIMITS && (!(await cap("teams:" + (cmd.ip || "?"), 3, 86400_000)) || !(await cap("teams", 10, 86400_000))))
				return err("Too many new teams today, try again tomorrow", 429);
			const id = random(8);
			const key = `f1p_${id}${random(24)}`;
			await st.put("team:" + id, { name: cmd.teamName, webhook: cmd.webhook, key, created: now, owner: me ? cmd.uid : undefined, members: me ? { [cmd.uid]: now } : {} });
			if (me) { if (!me.teams.includes(id)) me.teams.push(id); await saveMe(); }
			return Response.json({ id, key });
		}

		const denied = await auth();
		if (denied) return denied;
		const m = me!;

		switch (cmd.op) {
			case "presence": {
				// what friends and teammates see changed (what you watch, or you came online): they hear it now
				const seenChange = JSON.stringify(m.status ?? null) !== JSON.stringify(cmd.status || null) || now - m.seen > 90_000;
				const teamChange: string[] = [];
				m.status = cmd.status || null;
				m.seen = now;
				// friends made through a friend link the app hasn't heard about yet (still in its inbox) stay
				const pending = ((await st.get<any[]>("inbox:" + cmd.uid)) || []).filter((e) => e.type === "friend").map((e) => e.id);
				m.friends = [...new Set([...(cmd.friends as string[]), ...pending])].slice(0, 300);
				let teams: string[] = cmd.teams.slice(0, 20);
				const removed: string[] = []; // teams whose owner removed this app: it drops their key
				for (const tid of teams) {
					const t = await st.get<TeamRec>("team:" + tid);
					// banned, or an old key (from before a removal) used by an app that wasn't in the team then
					// (a removed member with a new identity): drop it
					if (t?.banned?.[cmd.uid] !== undefined || ((cmd.oldKey || []).includes(tid) && t?.members?.[cmd.uid] === undefined)) removed.push(tid);
				}
				teams = teams.filter((tid) => !removed.includes(tid));
				for (const tid of new Set([...m.teams, ...teams])) {
					const t = await st.get<TeamRec>("team:" + tid);
					if (!t) continue;
					t.members ||= {};
					const was = t.members[cmd.uid];
					if (teams.includes(tid)) t.members[cmd.uid] = now;
					else delete t.members[cmd.uid];
					if ((was === undefined) !== !teams.includes(tid)) teamChange.push(tid); // joined or left
					if (was === undefined || !teams.includes(tid) || now - was > 3600_000) await st.put("team:" + tid, t);
				}
				m.teams = teams;
				await saveMe();
				// your planned parties: answers stay with a plan that stays; a plan that's gone is cancelled
				let planChange = false;
				if (Array.isArray(cmd.plans)) {
					const old = (await st.get<PlanRec[]>("plans:" + cmd.uid)) || [];
					const next: PlanRec[] = (cmd.plans as PlanIn[]).map((p) => ({ ...p, rsvp: old.find((o) => o.id === p.id)?.rsvp || {} }));
					const bare = (l: PlanRec[]) => JSON.stringify(l.map(({ rsvp, ...p }) => p));
					if (bare(old) !== bare(next)) {
						planChange = true;
						if (next.length) await st.put("plans:" + cmd.uid, next);
						else await st.delete("plans:" + cmd.uid);
					}
				}
				if (seenChange || planChange) this.poke(await watchers(cmd.uid, m));
				for (const tid of teamChange) this.poke(await teamPeople(tid, cmd.uid));

				const people = new Map<string, any>();
				const person = (id: string, u: User) => {
					let p = people.get(id);
					if (!p) {
						p = { id, name: u.name, pic: u.pic, seen: u.seen, status: now - u.seen < 90_000 ? u.status || null : null, friend: false, teams: [] };
						people.set(id, p);
					}
					return p;
				};
				for (const fid of m.friends) {
					const f = await user(fid);
					if (f?.friends.includes(cmd.uid)) person(fid, f).friend = true;
				}
				const teamsOut = [];
				for (const tid of m.teams) {
					const t = await st.get<TeamRec>("team:" + tid);
					if (!t) continue;
					const members = Object.entries(t.members || {}).filter(([id, seen]) => id !== cmd.uid && now - seen < 30 * 86400_000);
					for (const [id] of members) {
						const u = await user(id);
						if (u) person(id, u).teams.push(tid);
					}
					teamsOut.push({ id: tid, name: t.name, logo: t.logo, owner: t.owner === cmd.uid, ownerId: t.owner, members: members.length + 1,
						key: t.banned?.[cmd.uid] === undefined ? t.key : undefined }); // the current key (new after someone was removed)
				}
				// friend requests: the ones to you (with who sent them), and which teammates you asked
				const requests = [];
				for (const [k, at] of await st.list<number>({ prefix: "fq:" + cmd.uid + ":" })) {
					const from = k.split(":")[2];
					const u = await user(from);
					if (!u || now - at > 30 * 86400_000 || (m.friends.includes(from) && u.friends.includes(cmd.uid))) { await st.delete(k); continue; }
					requests.push({ id: from, name: u.name, pic: u.pic, at });
				}
				for (const p of people.values()) if (!p.friend && (await st.get("fq:" + p.id + ":" + cmd.uid)) !== undefined) p.asked = true;
				const events = (await st.get<object[]>("inbox:" + cmd.uid)) || [];
				if (events.length) await st.delete("inbox:" + cmd.uid);
				// planned parties you're invited to (your friends' and teammates') and your own, with every answer
				const plans = [];
				for (const [oid, oname] of [[cmd.uid, m.name], ...[...people.values()].map((p) => [p.id, p.name])]) {
					for (const p of (await st.get<PlanRec[]>("plans:" + oid)) || []) {
						if (p.at * 1000 < now - 6 * 3600_000) continue;
						plans.push({ id: p.id, owner: oid, ownerName: oname, mine: oid === cmd.uid, title: p.title, at: p.at, code: p.code, replay: p.replay, session: p.session,
							rsvp: Object.entries(p.rsvp).map(([id, r]) => ({ id, name: r.name, a: r.a, me: id === cmd.uid })) });
					}
				}
				return Response.json({ people: [...people.values()], teams: teamsOut, inbox: events, removed, requests, me: { pic: m.pic }, plans });
			}
			case "planRsvp": { // only friends and teammates of whoever planned it (they're the invited ones)
				if (cmd.owner !== cmd.uid && !(await mutual(m, cmd.uid, cmd.owner)) && !(await sharesTeam(m, cmd.uid, cmd.owner))) return err("You're not invited to this party", 403);
				if (!(await cap("rsvp:" + cmd.uid, 60, 3600_000))) return err("Too many answers this hour", 429);
				const list = (await st.get<PlanRec[]>("plans:" + cmd.owner)) || [];
				const p = list.find((x) => x.id === cmd.plan);
				if (!p) return err("This party isn't planned anymore", 404);
				if (cmd.answer) p.rsvp[cmd.uid] = { a: cmd.answer, name: m.name };
				else delete p.rsvp[cmd.uid];
				await st.put("plans:" + cmd.owner, list);
				const owner = await user(cmd.owner);
				this.poke([cmd.owner, ...(owner ? await watchers(cmd.owner, owner) : [])]);
				return Response.json({ ok: true });
			}
			case "setPic": { // your own profile picture ("" removes it)
				if (!(await cap("pic:" + cmd.uid, 30, 86400_000))) return err("Too many picture changes today", 429);
				if (cmd.pic) { await st.put("pic:u:" + cmd.uid, { data: cmd.pic }); m.pic = await picVersion(cmd.pic); }
				else { await st.delete("pic:u:" + cmd.uid); delete m.pic; }
				await saveMe();
				this.poke(await watchers(cmd.uid, m));
				return Response.json({ pic: m.pic || "" });
			}
			case "teamLogo": { // the team's logo, set by the one who started the team ("" removes it)
				const t = await st.get<TeamRec>("team:" + cmd.team);
				if (!t) return err("No such team", 404);
				if (t.owner !== cmd.uid) return err("Only the one who started the team can change its logo", 403);
				if (!(await cap("logo:" + cmd.team, 30, 86400_000))) return err("Too many logo changes today", 429);
				if (cmd.logo) { await st.put("pic:t:" + cmd.team, { data: cmd.logo }); t.logo = await picVersion(cmd.logo); }
				else { await st.delete("pic:t:" + cmd.team); delete t.logo; }
				await st.put("team:" + cmd.team, t);
				this.poke(await teamPeople(cmd.team, cmd.uid));
				return Response.json({ logo: t.logo || "" });
			}
			case "teamRename": {
				const t = await st.get<TeamRec>("team:" + cmd.team);
				if (!t) return err("No such team", 404);
				if (t.owner !== cmd.uid) return err("Only the one who started the team can rename it", 403);
				t.name = cmd.teamName;
				await st.put("team:" + cmd.team, t);
				this.poke(await teamPeople(cmd.team, cmd.uid));
				return new Response("ok");
			}
			case "teamKick": { // the owner removes someone; they can come back only with a new team link
				const t = await st.get<TeamRec>("team:" + cmd.team);
				if (!t) return err("No such team", 404);
				if (t.owner !== cmd.uid) return err("Only the one who started the team can remove people", 403);
				if (!/^[0-9a-f]{12}$/.test(cmd.member) || cmd.member === cmd.uid) return err("Bad request");
				if (t.members) delete t.members[cmd.member];
				(t.banned ||= {})[cmd.member] = now;
				// a new team key: the removed one keeps the old key, which then only lets members who stay pick up
				// the new one at their next check-in (no new team links, no Discord posts with it)
				t.oldKeys = [t.key, ...(t.oldKeys || [])].slice(0, 5);
				t.key = `f1p_${cmd.team}${random(24)}`;
				await st.put("team:" + cmd.team, t);
				await inbox(cmd.member, { type: "kicked", team: t.name, name: m.name });
				this.poke(await teamPeople(cmd.team, cmd.uid));
				return new Response("ok");
			}
			case "teamLeave": {
				const t = await st.get<TeamRec>("team:" + cmd.team);
				if (t?.members?.[cmd.uid] !== undefined) { delete t.members[cmd.uid]; await st.put("team:" + cmd.team, t); }
				m.teams = m.teams.filter((x) => x !== cmd.team);
				await saveMe();
				this.poke(await teamPeople(cmd.team, cmd.uid));
				return new Response("ok");
			}
			case "teamInviteFriend": {
				const t = await st.get<TeamRec>("team:" + cmd.team);
				if (!t?.members?.[cmd.uid]) return err("You're not in that team", 403);
				if (!(await mutual(m, cmd.uid, cmd.to))) return err("You can only invite friends", 403);
				if (!(await cap("teaminv:" + cmd.uid, 30, 86400_000))) return err("Too many invites today", 429);
				await inbox(cmd.to, { type: "team", token: await teamLink(cmd.team, 1), team: t.name, from: cmd.uid, name: m.name });
				return new Response("ok");
			}
			case "friendLink": {
				if (!(await cap("fl:" + cmd.uid, 20, 86400_000))) return err("Too many friend links today", 429);
				const token = random(16);
				await st.put("fl:" + token, { from: cmd.uid, exp: now + 7 * 86400_000, uses: 10 });
				await saveMe();
				return Response.json({ token });
			}
			case "friendRedeem": {
				if (!(await cap("tries", 60, 3600_000))) return err("Too many tries, try again later", 429);
				const l = await st.get<{ from: string; exp: number; uses: number }>("fl:" + cmd.token);
				if (!l || l.exp < now || l.uses <= 0) return err("This friend link has expired. Ask for a new one.", 410);
				if (l.from === cmd.uid) return err("That's your own friend link: send it to a friend", 400);
				const other = await user(l.from);
				if (!other) return err("This friend link has expired. Ask for a new one.", 410);
				l.uses--;
				await st.put("fl:" + cmd.token, l);
				if (!m.friends.includes(l.from)) m.friends.push(l.from);
				if (!other.friends.includes(cmd.uid)) { other.friends.push(cmd.uid); await st.put("u:" + l.from, other); }
				await saveMe();
				await inbox(l.from, { type: "friend", id: cmd.uid, name: m.name });
				return Response.json({ id: l.from, name: other.name });
			}
			case "friendAsk": { // a friend request to a teammate (they asked you already: friends now)
				if (cmd.to === cmd.uid || !/^[0-9a-f]{12}$/.test(cmd.to || "")) return err("Bad request");
				if (await mutual(m, cmd.uid, cmd.to)) return Response.json({ friends: true, already: true });
				if (!(await sharesTeam(m, cmd.uid, cmd.to))) return err("You can send a friend request to people in your teams", 403);
				if ((await st.get("fq:" + cmd.uid + ":" + cmd.to)) !== undefined) return this.people({ ...cmd, op: "friendAccept" });
				if (!(await cap("fq:" + cmd.uid, 30, 86400_000))) return err("Too many friend requests today", 429);
				await st.put("fq:" + cmd.to + ":" + cmd.uid, now);
				this.poke([cmd.to]);
				return Response.json({ sent: true });
			}
			case "friendAccept": { // only a request that was really sent makes friends
				const k = "fq:" + cmd.uid + ":" + cmd.to;
				const other = await user(cmd.to);
				if (other && (await mutual(m, cmd.uid, cmd.to))) { await st.delete(k); return Response.json({ friends: true, already: true, id: cmd.to, name: other.name }); }
				if ((await st.get(k)) === undefined || !other) return err("That friend request isn't there anymore", 410);
				await st.delete(k);
				if (!m.friends.includes(cmd.to)) m.friends.push(cmd.to);
				if (!other.friends.includes(cmd.uid)) { other.friends.push(cmd.uid); await st.put("u:" + cmd.to, other); }
				await saveMe();
				await inbox(cmd.to, { type: "friend", id: cmd.uid, name: m.name, accepted: true });
				return Response.json({ friends: true, id: cmd.to, name: other.name });
			}
			case "unfriend": { // both sides: the other app drops you too (an inbox event), and open requests go
				if (!/^[0-9a-f]{12}$/.test(cmd.to || "")) return err("Bad request");
				m.friends = m.friends.filter((f) => f !== cmd.to);
				await saveMe();
				const mine = (await st.get<any[]>("inbox:" + cmd.uid)) || [];
				if (mine.some((e) => e.type === "friend" && e.id === cmd.to)) await st.put("inbox:" + cmd.uid, mine.filter((e) => !(e.type === "friend" && e.id === cmd.to)));
				const other = await user(cmd.to);
				if (other) {
					other.friends = other.friends.filter((f) => f !== cmd.uid);
					await st.put("u:" + cmd.to, other);
					// a friend link they used but haven't heard about yet must not make you friends again
					const box = ((await st.get<any[]>("inbox:" + cmd.to)) || []).filter((e) => !(e.type === "friend" && e.id === cmd.uid));
					await st.put("inbox:" + cmd.to, box);
					await inbox(cmd.to, { type: "unfriend", id: cmd.uid, name: m.name });
				}
				await st.delete("fq:" + cmd.uid + ":" + cmd.to);
				await st.delete("fq:" + cmd.to + ":" + cmd.uid);
				return new Response("ok");
			}
			case "friendDecline": {
				await st.delete("fq:" + cmd.uid + ":" + cmd.to);
				this.poke([cmd.to]); // their "Request sent" goes
				return new Response("ok");
			}
			case "send": { // party invite to friends / teammates, in their app
				if (!(await cap("send:" + cmd.uid, 60, 3600_000))) return err("Too many invites this hour", 429);
				let sent = 0;
				for (const to of (cmd.to as string[]).slice(0, 50)) {
					if (to === cmd.uid || !((await mutual(m, cmd.uid, to)) || (await sharesTeam(m, cmd.uid, to)))) continue;
					await inbox(to, { type: "party", from: cmd.uid, name: m.name, code: cmd.code, title: cmd.title || "" });
					sent++;
				}
				await saveMe();
				return Response.json({ sent });
			}
		}
		return err("Bad request");
	}

	private broadcast(msg: object, tag?: string, skip?: WebSocket) {
		const data = JSON.stringify(msg);
		for (const ws of this.ctx.getWebSockets(tag)) {
			if (ws === skip) continue;
			try { ws.send(data); } catch {}
		}
	}

	// Member list goes out on joins/leaves and guest reports (reports come every few seconds per guest).
	private sendMembers(closing?: WebSocket) {
		const members = this.ctx.getWebSockets()
			.filter((ws) => ws !== closing)
			.map((ws) => ws.deserializeAttachment() as Attachment)
			.filter((a) => !a.people)
			.map(({ role, name, id, v, drift, at, status, x }) => ({ role, name: id ? `${name}#${id}` : name, v: v || undefined, drift, at, status, x }));
		this.broadcast({ t: "members", members }, undefined, closing);
	}
}

// The page behind an invite link: opens the F1 Party app on this party (f1party://join/CODE), with a
// download link for people who don't have it yet. Discord only makes https links clickable.
function joinPage(code: string): Response {
	const app = `f1party://join/${code}`;
	const html = `<!doctype html><html lang="en"><head><meta charset="utf-8">
<meta name="viewport" content="width=device-width, initial-scale=1"><title>Join F1 Party ${code}</title>
<meta property="og:title" content="Join my F1 Party: ${code}">
<meta property="og:description" content="Watch F1 in sync with friends in MultiViewer.">
<style>body{margin:0;min-height:100vh;display:grid;place-items:center;background:#0c0d10;color:#eef0f3;font:15px/1.5 system-ui,sans-serif}
main{max-width:380px;padding:24px;text-align:center}h1{font-size:22px;margin:0 0 6px}.code{font:700 34px/1.2 system-ui;letter-spacing:.18em;margin:14px 0}
a.btn{display:inline-block;background:#e10600;color:#fff;text-decoration:none;font-weight:600;padding:11px 18px;border-radius:7px}
p{color:#8a909c}a{color:#ff7a72}</style></head><body><main>
<h1>Join this F1 Party</h1><div class="code">${code}</div>
<a class="btn" href="${app}">Open in F1 Party</a>
<p>Nothing happens? Get F1 Party from <a href="https://github.com/Jeremy0538/f1party/releases/latest">GitHub</a>, then click the button again, or enter the code in the app.</p>
</main><script>location.href=${JSON.stringify(app)};</script></body></html>`;
	return new Response(html, { headers: { "content-type": "text/html; charset=utf-8", "cache-control": "no-store" } });
}

// Group Discord invites: the apps send the group key and the plain facts (name, code, session, time), never
// text; the relay checks the key and the limits and writes the message itself, so a leaked key can only post
// ordinary invites for real parties, and the webhook URL itself never leaves the relay.
const KINDS = new Set(["invite", "plan", "remind"]);
// Names and titles go into Discord markdown: keep letters, digits, spaces and plain punctuation only.
const clean = (v: unknown, max: number) =>
	String(v ?? "").replace(/[^\p{L}\p{N} .,:;'!?&+\-·()]/gu, " ").replace(/[()]/g, "").replace(/\s+/g, " ").trim().slice(0, max);

function sameKey(a: string, b: string): boolean {
	const x = new TextEncoder().encode(a), y = new TextEncoder().encode(b);
	let diff = x.length ^ y.length;
	for (let i = 0; i < Math.max(x.length, y.length); i++) diff |= (x[i] ?? 0) ^ (y[i] ?? 0);
	return diff === 0;
}

type Team = { id: string; name: string; webhook: string; key: string; oldKeys?: string[] };
type TeamRec = { name: string; webhook: string; key: string; oldKeys?: string[]; created: number; owner?: string; members?: Record<string, number>; banned?: Record<string, number>; logo?: string };
type PlanIn = { id: string; title: string; at: number; code: string; replay: boolean; session: number };
type PlanRec = PlanIn & { rsvp: Record<string, { a: string; name: string }> };
type User = { secret: string; name: string; status?: any; seen: number; friends: string[]; teams: string[]; pic?: string };
const groupRoom = (env: Env) => env.ROOMS.get(env.ROOMS.idFromName("__group"));
const groupCmd = (env: Env, cmd: object) => groupRoom(env).fetch("https://room/internal/group", { method: "POST", body: JSON.stringify(cmd) });

async function sha256(s: string): Promise<string> {
	const d = await crypto.subtle.digest("SHA-256", new TextEncoder().encode(s));
	return [...new Uint8Array(d)].map((b) => b.toString(16).padStart(2, "0")).join("");
}

// Pictures: small square images the apps make themselves (128 px), as a data URL of at most ~48 KB. The
// version is the start of its sha256: the apps fetch a picture again only when it changed.
const PIC_RE = /^data:image\/(png|jpeg|webp);base64,[A-Za-z0-9+/]+={0,2}$/;
const picOK = (v: unknown) => v === "" || (typeof v === "string" && v.length <= 64_000 && PIC_RE.test(v));
const picVersion = async (data: string) => (await sha256(data)).slice(0, 10);

async function setPic(req: Request, env: Env): Promise<Response> {
	const body = await readJSON(req);
	if (!body || !picOK(body.pic ?? "")) return new Response("That picture isn't a small PNG, JPEG or WebP", { status: 400 });
	return forward(await groupCmd(env, { op: "setPic", ...who(body), pic: body.pic || "" }));
}

async function getPic(env: Env, kind: string, id: string, versioned: boolean): Promise<Response> {
	const res = await groupCmd(env, { op: "picGet", kind, id });
	if (!res.ok) return new Response("No picture", { status: 404, headers: { "cache-control": "public, max-age=300" } });
	const { data } = (await res.json()) as { data: string };
	const m = /^data:(image\/[a-z]+);base64,(.*)$/.exec(data);
	if (!m) return new Response("No picture", { status: 404 });
	const bytes = Uint8Array.from(atob(m[2]), (c) => c.charCodeAt(0));
	return new Response(bytes, { headers: { "content-type": m[1], "cache-control": versioned ? "public, max-age=31536000, immutable" : "public, max-age=300" } });
}

async function teamById(env: Env, id: string): Promise<Team | null> {
	if (!/^[A-Za-z0-9]{8}$/.test(id)) return null;
	const res = await groupCmd(env, { op: "teamGet", team: id });
	return res.ok ? { id, ...((await res.json()) as Omit<Team, "id">) } : null;
}

// teamByKey: the team this key belongs to. A key from before someone was removed from the team (the team got a
// new key then) only counts with oldOK: the check-in, where a member who is still in the team gets the new key.
async function teamByKey(env: Env, key: unknown, oldOK = false): Promise<Team | null> {
	if (typeof key !== "string" || key.length > 200) return null;
	const m = /^f1p_([A-Za-z0-9]{8})[A-Za-z0-9]{24}$/.exec(key);
	if (!m) return null;
	const t = await teamById(env, m[1]);
	if (!t) return null;
	if (sameKey(key, t.key)) return t;
	return oldOK && (t.oldKeys || []).some((k) => sameKey(key, k)) ? t : null;
}

const readJSON = async (req: Request): Promise<any> => { try { return await req.json(); } catch { return null; } };
const forward = async (res: Response) => (res.ok ? res : new Response(await res.text(), { status: res.status }));

// The fields every signed-in call carries: the app's fixed id, its secret and its display name.
const who = (body: any) => ({ uid: String(body?.id || ""), secret: String(body?.secret || ""), name: clean(body?.name, 24) });

// What the app reports it's doing, kept to known fields.
function cleanStatus(s: any) {
	if (!s || (s.mode !== "host" && s.mode !== "guest")) return null;
	const code = String(s.code || "").toUpperCase();
	return { mode: s.mode, code: CODE_RE.test(code) ? code : "", title: clean(s.title, 80), live: !!s.live };
}

// Presence: report yourself, get your friends' and teammates' status, your teams and your inbox.
async function people(req: Request, env: Env): Promise<Response> {
	const body = await readJSON(req);
	if (!body) return new Response("Bad request", { status: 400 });
	const friends = (Array.isArray(body.friends) ? body.friends : []).map(String).filter((f: string) => /^[0-9a-f]{12}$/.test(f));
	const teams: string[] = [];
	const keyOf = new Map<string, string>();
	const lost: string[] = []; // keys that no longer work (team gone, or the owner removed you): the app drops them
	const oldKey: string[] = []; // teams this app only has a key from before a removal for
	for (const key of (Array.isArray(body.teams) ? body.teams : []).slice(0, 20)) {
		const t = await teamByKey(env, key, true);
		if (t) { teams.push(t.id); keyOf.set(t.id, String(key)); if (!sameKey(String(key), t.key)) oldKey.push(t.id); } else lost.push(String(key));
	}
	const res = await groupCmd(env, { op: "presence", ...who(body), status: cleanStatus(body.status), friends, teams, oldKey, plans: cleanPlans(body.plans) });
	if (!res.ok) return forward(res);
	const { removed, ...out } = (await res.json()) as { removed?: string[] };
	for (const id of removed || []) if (keyOf.has(id)) lost.push(keyOf.get(id)!);
	return Response.json({ ...out, lost }, { headers: { "cache-control": "no-store" } });
}

// A new team: name + the team's Discord webhook (checked with Discord first). Answers the team key.
async function teamCreate(req: Request, env: Env): Promise<Response> {
	const body = await readJSON(req);
	const teamName = clean(body?.teamName ?? body?.name, 32);
	const webhook = String(body?.webhook || "").trim();
	if (!teamName) return new Response("Give your team a name", { status: 400 });
	if (!/^https:\/\/(discord|discordapp|canary\.discord|ptb\.discord)\.com\/api\/webhooks\/\d+\/[A-Za-z0-9_-]+$/.test(webhook))
		return new Response("That isn't a Discord webhook URL", { status: 400 });
	if (env.SKIP_WEBHOOK_CHECK !== "1") {
		const check = await fetch(webhook);
		if (!check.ok) return new Response("Discord doesn't know that webhook (deleted?)", { status: 400 });
	}
	const res = await groupCmd(env, {
		op: "teamCreate", ...who(body), teamName, ip: req.headers.get("cf-connecting-ip") || "",
		webhook: webhook.replace(/^https:\/\/(discordapp|canary\.discord|ptb\.discord)\.com/, "https://discord.com"),
	});
	if (!res.ok) return forward(res);
	const { key } = (await res.json()) as { key: string };
	return Response.json({ key, name: teamName });
}

// Team actions that need both the team key (proof you're in it) and who you are.
async function teamAction(req: Request, env: Env, op: string): Promise<Response> {
	const body = await readJSON(req);
	const team = await teamByKey(env, body?.key);
	if (!team) return new Response("Unknown team key", { status: 403 });
	const extra: any = {};
	if (op === "teamRename") { extra.teamName = clean(body.teamName, 32); if (!extra.teamName) return new Response("Give your team a name", { status: 400 }); }
	if (op === "teamInviteFriend") extra.to = String(body.to || "");
	if (op === "teamKick") extra.member = String(body.member || "");
	if (op === "teamLogo") { if (!picOK(body.logo ?? "")) return new Response("That logo isn't a small PNG, JPEG or WebP", { status: 400 }); extra.logo = body.logo || ""; }
	return forward(await groupCmd(env, { op, ...who(body), team: team.id, ...extra }));
}

async function teamInfo(req: Request, env: Env): Promise<Response> {
	const team = await teamByKey(env, (await readJSON(req))?.key);
	return team ? Response.json({ name: team.name }) : new Response("Unknown team key", { status: 403 });
}

async function friendLink(req: Request, env: Env, origin: string): Promise<Response> {
	const res = await groupCmd(env, { op: "friendLink", ...who(await readJSON(req)) });
	if (!res.ok) return forward(res);
	return Response.json({ url: `${origin}/friend/${((await res.json()) as { token: string }).token}` });
}

async function friendRedeem(req: Request, env: Env): Promise<Response> {
	const body = await readJSON(req);
	const token = String(body?.token || "");
	if (!/^[A-Za-z0-9]{12,32}$/.test(token)) return new Response("Bad request", { status: 400 });
	return forward(await groupCmd(env, { op: "friendRedeem", ...who(body), token }));
}

// Friend requests between teammates: ask, accept, decline (body: id, secret, name, to).
async function friendOp(req: Request, env: Env, op: string): Promise<Response> {
	const body = await readJSON(req);
	const to = String(body?.to || "");
	if (!/^[0-9a-f]{12}$/.test(to)) return new Response("Bad request", { status: 400 });
	return forward(await groupCmd(env, { op, ...who(body), to }));
}

// Your planned parties as the app sends them on each check-in (#24); undefined from apps without plans support,
// so their plans on the relay stay as they are.
function cleanPlans(v: any): PlanIn[] | undefined {
	if (!Array.isArray(v)) return undefined;
	const now = Date.now() / 1000;
	return v.slice(0, 10).filter((p) => p && typeof p.id === "string" && /^[A-Za-z0-9]{4,12}$/.test(p.id) && CODE_RE.test(String(p.code || "").toUpperCase()) &&
		typeof p.at === "number" && Number.isFinite(p.at) && Math.abs(p.at - now) < 366 * 86400)
		.map((p) => ({ id: p.id, title: clean(p.title, 80), at: Math.round(p.at), code: String(p.code).toUpperCase(), replay: !!p.replay,
			session: Number.isInteger(p.session) && p.session > 0 && p.session < 1e9 ? p.session : 0 }));
}

// RSVP to a friend's or teammate's planned party: going, maybe, no, or "" to take your answer back (#24).
async function planRsvp(req: Request, env: Env): Promise<Response> {
	const body = await readJSON(req);
	const owner = String(body?.owner || ""), plan = String(body?.plan || ""), answer = String(body?.answer ?? "");
	if (!/^[0-9a-f]{12}$/.test(owner) || !/^[A-Za-z0-9]{4,12}$/.test(plan) || !["going", "maybe", "no", ""].includes(answer))
		return new Response("Bad request", { status: 400 });
	return forward(await groupCmd(env, { op: "planRsvp", ...who(body), owner, plan, answer }));
}

async function sendInvites(req: Request, env: Env): Promise<Response> {
	const body = await readJSON(req);
	const code = String(body?.code || "").toUpperCase();
	if (!CODE_RE.test(code)) return new Response("Bad request", { status: 400 });
	const to = (Array.isArray(body.to) ? body.to : []).map(String).filter((f: string) => /^[0-9a-f]{12}$/.test(f));
	return forward(await groupCmd(env, { op: "send", ...who(body), to, code, title: clean(body.title, 80) }));
}

async function postToDiscord(req: Request, env: Env, origin: string): Promise<Response> {
	const body = await readJSON(req);
	const team = await teamByKey(env, body?.key);
	if (!team) return new Response("Unknown team key", { status: 403 });
	const kind = String(body.kind);
	const code = String(body.code || "").toUpperCase();
	if (!KINDS.has(kind) || !CODE_RE.test(code)) return new Response("Bad request", { status: 400 });
	const name = clean(body.name, 32) || "Someone";
	const title = clean(body.title, 80);
	const at = Math.floor(Number(body.at) || 0);
	const now = Date.now() / 1000;
	if (kind !== "invite" && (!title || at < now - 600 || at > now + 60 * 86400)) return new Response("Bad request", { status: 400 });

	const check = async (room: string, k: string, needHost = false) => {
		const res = await env.ROOMS.get(env.ROOMS.idFromName(room)).fetch(`https://room/internal/allow?kind=${encodeURIComponent(k)}&needHost=${needHost ? 1 : 0}`);
		return res.ok ? null : new Response(await res.text(), { status: res.status });
	};
	// the short cooldown per team: one post to each team the host picked, not only the first
	const refused = (await check(code, kind + ":" + team.id, kind === "invite")) || (await check("__global:" + team.id, "global"));
	if (refused) return refused;

	const join = `[Join the party](<${origin}/join/${code}>)`;
	const download = "\nNo F1 Party yet? [Download it](<https://github.com/Jeremy0538/f1party/releases/latest>)";
	let text: string;
	if (kind === "invite") {
		text = `🏁 **${name}** is hosting an F1 Party` + (title ? `\n📺 **${title}**` : "") + `\nCode: **${code}** · ${join}` + download;
	} else if (kind === "plan") {
		text = `🗓️ **${name}** plans an F1 Party\n📺 **${title}**\n⏰ <t:${at}:F> (<t:${at}:R>)\nCode: **${code}** · ${join} (from the start time)` + download;
	} else {
		text = `⏰ **${title}** starts <t:${at}:R>: ${name}'s F1 Party\nCode: **${code}** · ${join}`;
	}
	const res = await fetch(team.webhook + "?wait=true", {
		method: "POST",
		headers: { "content-type": "application/json" },
		body: JSON.stringify({ username: "F1 Party", content: text, allowed_mentions: { parse: [] } }),
	});
	if (!res.ok) return new Response("Discord: " + res.status, { status: 502 });
	return new Response("ok");
}

// Team links: anyone in a team makes a link (valid 7 days, 5 uses); opening it starts F1 Party
// (f1party://group/TOKEN), which trades the token here for the team key. The link never holds the key.
async function groupInvite(req: Request, env: Env, origin: string): Promise<Response> {
	const team = await teamByKey(env, (await readJSON(req))?.key);
	if (!team) return new Response("Unknown team key", { status: 403 });
	const res = await groupCmd(env, { op: "create", team: team.id });
	if (!res.ok) return new Response(await res.text(), { status: res.status });
	const { token } = (await res.json()) as { token: string };
	return Response.json({ url: `${origin}/group/${token}` });
}

async function groupRedeem(req: Request, env: Env): Promise<Response> {
	const body = await readJSON(req);
	const token = String(body?.token || "");
	if (!/^[A-Za-z0-9]{12,32}$/.test(token)) return new Response("Bad request", { status: 400 });
	const res = await groupCmd(env, { op: "redeem", token, uid: String(body?.id || "") });
	if (!res.ok) return new Response(await res.text(), { status: res.status });
	const team = await teamById(env, ((await res.json()) as { team: string }).team);
	if (!team) return new Response("That team doesn't exist any more", { status: 410 });
	return Response.json({ key: team.key, name: team.name }, { headers: { "cache-control": "no-store" } });
}

function groupPage(token: string): Response {
	const app = `f1party://group/${token}`;
	const html = `<!doctype html><html lang="en"><head><meta charset="utf-8">
<meta name="viewport" content="width=device-width, initial-scale=1"><title>Join our F1 Party team</title>
<meta property="og:title" content="Join our F1 Party team">
<meta property="og:description" content="One click puts you in our team: party invites go to our Discord channel.">
<style>body{margin:0;min-height:100vh;display:grid;place-items:center;background:#0c0d10;color:#eef0f3;font:15px/1.5 system-ui,sans-serif}
main{max-width:400px;padding:24px;text-align:center}h1{font-size:22px;margin:0 0 10px}
a.btn{display:inline-block;background:#e10600;color:#fff;text-decoration:none;font-weight:600;padding:11px 18px;border-radius:7px;margin:8px 0}
p{color:#8a909c}a{color:#ff7a72}</style></head><body><main>
<h1>Join our F1 Party team</h1>
<p>Your team is our group of friends: every party invite goes to our Discord channel. One click and you're in, nothing to paste.</p>
<a class="btn" href="${app}">Open in F1 Party</a>
<p>Nothing happens? Get F1 Party from <a href="https://github.com/Jeremy0538/f1party/releases/latest">GitHub</a>, start it once, then click the button again.</p>
<p>The link works for 7 days.</p>
</main><script>location.href=${JSON.stringify(app)};</script></body></html>`;
	return new Response(html, { headers: { "content-type": "text/html; charset=utf-8", "cache-control": "no-store", "x-robots-tag": "noindex" } });
}

function friendPage(token: string): Response {
	const app = `f1party://friend/${token}`;
	const html = `<!doctype html><html lang="en"><head><meta charset="utf-8">
<meta name="viewport" content="width=device-width, initial-scale=1"><title>Watch F1 with me</title>
<meta property="og:title" content="Watch F1 with me in F1 Party">
<meta property="og:description" content="Add me as a friend: see what I'm watching and join in one click.">
<style>body{margin:0;min-height:100vh;display:grid;place-items:center;background:#0c0d10;color:#eef0f3;font:15px/1.5 system-ui,sans-serif}
main{max-width:400px;padding:24px;text-align:center}h1{font-size:22px;margin:0 0 10px}
a.btn{display:inline-block;background:#e10600;color:#fff;text-decoration:none;font-weight:600;padding:11px 18px;border-radius:7px;margin:8px 0}
p{color:#8a909c}a{color:#ff7a72}</style></head><body><main>
<h1>Watch F1 with me</h1>
<p>F1 Party lets us watch F1 in sync in MultiViewer. This link adds me as your friend, so you see what I'm watching and can join in one click.</p>
<a class="btn" href="${app}">Open in F1 Party</a>
<p>No F1 Party yet? <a href="https://github.com/Jeremy0538/f1party/releases/latest">Download it</a>, start it once, then click the button again.</p>
<p>The link works for 7 days.</p>
</main><script>location.href=${JSON.stringify(app)};</script></body></html>`;
	return new Response(html, { headers: { "content-type": "text/html; charset=utf-8", "cache-control": "no-store", "x-robots-tag": "noindex" } });
}

// An app's push line (see Room.peopleSocket): its id and secret come as headers, checked by the group object.
async function peopleSocket(req: Request, env: Env): Promise<Response> {
	if (req.headers.get("Upgrade") !== "websocket") return new Response("Expected WebSocket", { status: 426 });
	const fwd = new Request("https://room/internal/peoplews", req);
	return groupRoom(env).fetch(fwd);
}
