"""Firefox/Marionette console regression harness, stdlib only.
Run inside a disposable image with Firefox and this directory's UI assets at
/tmp/console-ui. HTTP and Marionette bind to loopback only; all identities fake.
"""
import datetime
import base64
import http.server
import json
import pathlib
import socket
import subprocess
import threading
import time
from urllib.parse import urlparse

ROOT = pathlib.Path('/tmp/console-ui')
NOW = datetime.datetime.now(datetime.timezone.utc).isoformat()
EXPIRY = (datetime.datetime.now(datetime.timezone.utc)+datetime.timedelta(minutes=8)).isoformat()
workspaces = [dict(name='shell', label='Terminal', persistent=True, idle_seconds=900),
    dict(name='temp', label='Temporary terminal', description='A sandbox for quick tests.', persistent=False, idle_seconds=900),
    dict(name='docker', label='Terminal with Docker', connection_name='Terminal with Docker', persistent=True, idle_seconds=900),
    dict(name='desktop', label='Desktop', desktop=True, persistent=True)]
sessions = [dict(session_id='terminal',workspace='temp',persistent=False,running=True,
    started_at=NOW,last_activity=NOW,idle_expires_at=EXPIRY),
    dict(session_id='desktop',workspace='desktop',persistent=True,running=True,desktop=True)]
SIZE = dict(workspace='desktop',chosen='',default='1280x800',size='1280x800')
posted = []
# What the stub answers; the admin and automatic start checks change it.
state = dict(roles=[], sessions=sessions, forbid=False, slow_lookup=False, lookups=0,
    snapshots=[], home_remove=False, conflict=False, after_wipe=None)
admin = {
    'entitlements': dict(editable=True, entitlements=dict(default='allow', workspaces=dict(docker=['devs'], gone=['ops']))),
    'netpolicy': dict(dns_entries=[dict(name='files.internal', ip='10.0.0.5')], egress_allow=[]),
    'audit': dict(entries=[]),
    'departed': dict(departed=[]),
}

class Handler(http.server.BaseHTTPRequestHandler):
    def log_message(self, *args):
        pass

    def do_GET(self):
        path = urlparse(self.path).path
        data = None
        if path == '/ui/api/me': data = dict(linked=True,roles=state['roles'],home_remove=state['home_remove'])
        elif path == '/ui/api/workspaces': data = workspaces
        elif path == '/ui/api/sessions':
            data = state['sessions'];state['lookups']+=1
            # Holds the lookup of the automatic start, which follows the first list.
            if state['slow_lookup'] and state['lookups']>1: time.sleep(1.5)
        elif path == '/ui/api/desktop-size/desktop': data = SIZE
        elif path.startswith('/ui/api/admin/'): data = admin[path.removeprefix('/ui/api/admin/')]
        elif path.startswith('/ui/api/'): data = dict(snapshots=state['snapshots'],keep=3)
        if data is not None:
            self.send_response(200);self.send_header('Content-Type','application/json');self.end_headers()
            self.wfile.write(json.dumps(data).encode());return
        name = path.removeprefix('/ui/') or 'index.html'
        if name not in ('index.html','app.js','app.css'):
            self.send_error(404);return
        self.send_response(200)
        self.send_header('Content-Type', {'html':'text/html','css':'text/css','js':'text/javascript'}[name.split('.')[-1]])
        self.end_headers();self.wfile.write((ROOT / name).read_bytes())

    def do_POST(self):
        body = json.loads(self.rfile.read(int(self.headers.get('Content-Length',0))) or b'null')
        posted.append((self.path,body))
        # A wipe makes its backup first, also when it fails afterwards.
        if self.path.endswith('/wipe-home') and state['after_wipe'] is not None: state['snapshots']=state['after_wipe']
        answer = dict(size=body['size'],restarted=body['size']!=SIZE['size']) if self.path.startswith('/ui/api/desktop-size/') else dict()
        self.send_response(409 if state['conflict'] else 403 if state['forbid'] else 200);self.send_header('Content-Type','application/json');self.end_headers()
        self.wfile.write(json.dumps(dict(error='forbidden') if state['forbid'] else dict(error='limit') if state['conflict'] else answer).encode())

    do_PUT = do_POST

server = http.server.ThreadingHTTPServer(('127.0.0.1',8099),Handler)
threading.Thread(target=server.serve_forever,daemon=True).start()

def starts():
    return [body for path, body in posted if path == '/ui/api/sessions']

for dark in (False,True):
    posted.clear();state.update(roles=[], sessions=sessions, forbid=False, snapshots=[], home_remove=False, conflict=False, after_wipe=None)
    profile = pathlib.Path('/tmp/console-profile-' + str(dark));profile.mkdir(exist_ok=True)
    (profile/'user.js').write_text('user_pref("marionette.port",2828);\nuser_pref("marionette.host","127.0.0.1");\nuser_pref("layout.css.prefers-color-scheme.content-override",'+('0' if dark else '1')+');\n')
    browser = subprocess.Popen(['firefox-esr','--headless','--marionette','--no-remote','--profile',str(profile),'about:blank'],stdout=open('/tmp/console-firefox.log','w'),stderr=subprocess.STDOUT)
    try:
        deadline=time.monotonic()+30
        while True:
            try: sock=socket.create_connection(('127.0.0.1',2828),timeout=1);break
            except OSError:
                if time.monotonic()>deadline: raise
                time.sleep(.2)
        sock.settimeout(20)
        def receive():
            length=b''
            while not length.endswith(b':'):
                part=sock.recv(1)
                if not part: raise EOFError('Marionette closed')
                length+=part
            count=int(length[:-1]);data=b''
            while len(data)<count:
                part=sock.recv(count-len(data))
                if not part: raise EOFError('Marionette closed')
                data+=part
            return json.loads(data)
        receive();sequence=0
        def command(name,args=None):
            global sequence
            sequence+=1;packet=json.dumps([0,sequence,name,args or {}]).encode()
            sock.sendall(str(len(packet)).encode()+b':'+packet)
            response=receive()
            assert response[1]==sequence and response[2] is None,response
            return response[3]
        def js(script):
            result=command('WebDriver:ExecuteScript',dict(script=script,args=[],newSandbox=False,sandbox='default'))
            return result.get('value',result) if isinstance(result,dict) else result
        def wait(script):
            for _ in range(100):
                value=js(script)
                if value:return value
                time.sleep(.05)
            raise AssertionError(script)
        def load():
            command('WebDriver:Navigate',dict(url='http://127.0.0.1:8099/ui/'))
        def screenshot(name):
            result=command('WebDriver:TakeScreenshot',dict(id=None,highlights=[],full=True))
            data=result.get('value') if isinstance(result,dict) else result
            pathlib.Path('/tmp/console-'+name+('-dark' if dark else '-light')+'.png').write_bytes(base64.b64decode(data))
        def key(value):
            element=command('WebDriver:FindElement',dict(using='css selector',value='dialog button'))
            element=element.get("value",element)
            uid=next(iter(element.values()))
            command('WebDriver:ElementSendKeys',dict(id=uid,text=value,value=[value]))
        command('WebDriver:NewSession',dict(capabilities={}))
        command('WebDriver:SetWindowRect',dict(width=1100,height=1000))
        command('WebDriver:Navigate',dict(url='http://127.0.0.1:8099/ui/'))
        wait('return document.querySelectorAll("#sessions > li").length === 2')
        assert js('return document.querySelectorAll(".terminal-preview").length')==1
        wait('return document.querySelector(".desktop-preview").textContent === "Preview unavailable"')
        # A failed or stopped preview keeps the size of an image preview (16:10).
        assert js('const r = document.querySelector(".desktop-preview").getBoundingClientRect(); return r.height > 100 && Math.abs(r.width / r.height - 1.6) < 0.1')
        assert js('return Array.from(document.querySelectorAll(".session-card")).every(c => c.children[0].className === "session-heading" && c.children[2].className === "session-actions")')
        assert js('return !document.querySelector("#workspaces") && Array.from(document.querySelectorAll("button")).every(b => b.textContent !== "Start")')
        assert js('return document.querySelector("#status").textContent')==''
        js('window.confirm=window.prompt=()=>{throw new Error("native popup forbidden")}; return true')
        screenshot('overview')
        js('window.scrollTo(0, 120); const b = document.querySelector("[data-session=desktop] .action-row button"); b.focus({preventScroll:true}); b.click(); return true')
        wait('return !!document.querySelector("dialog[open]")')
        assert js('return document.querySelector("dialog h2").textContent') == 'Reset session?'
        assert js('return document.querySelector("dialog button[type=submit]").className') == 'primary'
        assert js('return !/\\b\\d{1,2}\\/\\d{1,2}\\/\\d{4}\\b/.test(document.body.innerText)')
        assert js('return document.documentElement.scrollHeight <= window.innerHeight')
        assert js('return getComputedStyle(document.querySelector("dialog"),"::backdrop").position === "fixed"')
        screenshot('confirm')
        key('\ue00c')
        wait('return !document.querySelector("dialog")')
        assert js('return document.activeElement === document.querySelector("[data-session=desktop] .action-row button")')
        assert js('return !document.documentElement.classList.contains("dialog-open")')
        assert js('return !document.querySelector("#shares-section") && !document.querySelector("#share-link")')
        assert js('return Array.from(document.querySelectorAll("button")).every(b => !/share/i.test(b.textContent))')
        # A running persistent session: nothing is started.
        assert starts()==[]

        # Desktop size: only the persistent desktop has it, labelled, and it
        # changes only after Apply and the confirmation.
        size='document.querySelector("[data-session=desktop] .desktop-size")'
        wait('return !!'+size+' && !'+size+'.hidden')
        assert js('return document.querySelectorAll(".desktop-size").length')==1
        assert js('return '+size+'.querySelector("select").labels[0].textContent')=='Desktop size'
        assert js('return Array.from('+size+'.querySelectorAll("option"), o => o.value)')==['1280x800','1920x1080','2560x1440']
        assert js('return '+size+'.querySelector("option").textContent').endswith('(default)')
        apply='Array.from('+size+'.querySelectorAll("button")).find(b => b.textContent === "Apply")'
        assert js('return '+apply+'.disabled')
        # Choosing a size alone changes nothing.
        js('const s='+size+'.querySelector("select");s.value="2560x1440";s.dispatchEvent(new Event("change"));return true')
        assert posted==[] and not js('return '+apply+'.disabled'), posted
        assert js('return '+size+'.querySelectorAll("button").length')==1
        screenshot('size')
        js(apply+'.click(); return true')
        wait('return !!document.querySelector("dialog[open]")')
        assert 'programs installed outside the home folder are lost' in js('return document.querySelector("dialog p").textContent')
        assert posted==[], posted
        js('document.querySelector("dialog button[type=submit]").click(); return true')
        for _ in range(100):
            if posted:break
            time.sleep(.05)
        assert posted==[('/ui/api/desktop-size/desktop',dict(size='2560x1440'))], posted
        wait('return document.querySelector("#status").textContent.startsWith("Desktop size set to 2560 × 1440")')
        posted.clear()

        # A stored choice equal to the default can be cleared. It asks too:
        # another tab may have changed the size.
        SIZE.update(chosen='1280x800');load()
        wait('return !!'+size+' && !'+size+'.hidden')
        assert not js('return '+apply+'.disabled')
        js(apply+'.click(); return true')
        wait('return !!document.querySelector("dialog[open]")')
        assert 'Use the default desktop size' in js('return document.querySelector("dialog p").textContent') and posted==[], posted
        js('document.querySelector("dialog button[type=submit]").click(); return true')
        wait('return document.querySelector("#status").textContent === "Desktop size set to 1280 × 800."')
        assert posted==[('/ui/api/desktop-size/desktop',dict(size='1280x800'))], posted
        assert not js('return !!document.querySelector("dialog[open]")')
        SIZE.update(chosen='');posted.clear()

        # Without one, the first persistent workspace starts exactly once.
        state['sessions']=sessions[:1];load()
        wait('return document.querySelector("#status").textContent === "Started Terminal."')
        assert starts()==[dict(workspace='shell',persistent=True)], posted
        js('document.querySelector("[data-session=terminal] .action-row button").click(); return true')
        wait('return !!document.querySelector("dialog[open]")')
        js('document.querySelector("dialog button[type=submit]").click(); return true')
        wait('return document.querySelector("#status").textContent.startsWith("Reset ")')
        time.sleep(.3)
        assert len(starts())==1, posted

        # Remove also cancels a start that still waits for its session lookup.
        posted.clear();state.update(slow_lookup=True,lookups=0);load()
        wait('return !!document.querySelector("[data-session=terminal]")')
        assert js('return document.querySelector("[data-session=terminal] .workspace-description").textContent')=='A sandbox for quick tests.'
        for _ in range(100):
            if state['lookups']>1:break
            time.sleep(.05)
        js('document.querySelectorAll("[data-session=terminal] .action-row button")[1].click(); return true')
        wait('return !!document.querySelector("dialog[open]")')
        js('document.querySelector("dialog button").click(); return true')
        time.sleep(2)
        assert state['lookups']>1 and starts()==[], posted
        state['slow_lookup']=False

        # A refused start stays quiet and keeps the text of the empty list.
        posted.clear();state.update(sessions=[],forbid=True);load()
        for _ in range(100):
            if starts():break
            time.sleep(.05)
        wait('return document.querySelector("#status").textContent === "" && document.querySelector("#sessions").textContent.startsWith("No sessions.")')
        assert len(starts())==1, posted

        # Entitlements form: unknown names are kept, the saved JSON is right.
        posted.clear();state.update(roles=['termiplus-admin'],sessions=sessions,forbid=False);load()
        wait('return !document.querySelector("#admin-section").hidden')
        assert js('return document.querySelectorAll("#ent-rows > li").length')==5
        # A typed group name survives a redraw of the form.
        typed='document.querySelector("[data-workspace=docker] input")'
        js('const i = '+typed+'; i.value = "draft"; i.dispatchEvent(new Event("input", {bubbles: true})); return true')
        for value in ('deny','allow'):
            js('const s = document.querySelector("#ent-default"); s.value = "'+value+'"; s.dispatchEvent(new Event("change")); return true')
            assert js('return '+typed+'.value')=='draft'
        js('const i = '+typed+'; i.value = ""; i.dispatchEvent(new Event("input", {bubbles: true})); return true')
        js('const s = document.querySelector("[data-workspace=shell] select"); s.value = "groups"; s.dispatchEvent(new Event("change")); return true')
        js('const r = document.querySelector("[data-workspace=shell]"); r.querySelector("input").value = "staff"; Array.from(r.querySelectorAll("button")).find(b => b.textContent === "Add group").click(); return true')
        screenshot('admin')
        js('document.querySelector("#save-entitlements").click(); return true')
        wait('return !!document.querySelector("dialog[open]")')
        assert posted==[], posted
        js('document.querySelector("dialog button[type=submit]").click(); return true')
        wait('return document.querySelector("#status").textContent === "Saved the workspace entitlements."')
        assert posted==[('/ui/api/admin/entitlements',dict(default='allow',workspaces=dict(docker=['devs'],gone=['ops'],shell=['staff'])))], posted

        # A returned user whose homes are not all restored is listed; closing the
        # record asks first.
        assert js('return document.querySelector("#departed-section").hidden')
        posted.clear();admin['departed']=dict(departed=[dict(subject='s1',username='erin',reason='disabled',returned_at=NOW,error='home default exists'),dict(subject='s2',username='zoe',reason='disabled')]);load()
        wait('return !document.querySelector("#departed-section").hidden && !document.querySelector("#admin-section").hidden')
        assert js('return document.querySelectorAll("#departed > li").length')==1
        js('Array.from(document.querySelectorAll("#departed button")).find(b => b.textContent === "Mark as resolved").click(); return true')
        wait('return !!document.querySelector("dialog[open]")')
        assert posted==[], posted
        admin['departed']=dict(departed=[])
        js('document.querySelector("dialog button[type=submit]").click(); return true')
        wait('return document.querySelector("#departed-section").hidden')
        assert posted==[('/ui/api/admin/departed',dict(action='resolve',username='erin'))], posted

        # A DNS entry without a rule offers one; the port is left to the admin.
        button='Array.from(document.querySelectorAll("#np-dns button")).find(b => b.textContent === "Allow access")'
        assert js('return !!'+button)
        js(button+'.click(); return true')
        assert js('return Array.from(document.querySelectorAll("#np-egress input"), i => i.value)')==['10.0.0.5/32','']
        assert js('return !'+button)
        assert js('return document.querySelector("#np-dirty").textContent')=='Unsaved changes'
        js('document.querySelector("#np-discard").click(); return true')
        assert js('return document.querySelectorAll("#np-egress > *").length === 0 && document.querySelector("#np-dirty").textContent === "" && !!'+button)
        # Backups: the count, and at the limit a question before one is deleted.
        old=[dict(id='2026010%dT120000Z'%i,created='2026-01-0%dT12:00:00Z'%i,size=1) for i in (3,2,1)]
        posted.clear();state.update(roles=[],sessions=sessions,snapshots=old,home_remove=True);load()
        wait('return !!document.querySelector("#backups .home-head")')
        assert js('return document.querySelector("#backups .home-head .meta").textContent')=='3 of 3 backups'
        take='document.querySelector("#backups .home-head button.primary")'
        def dialog(click):
            js(click+'.click(); return true')
            wait('return !!document.querySelector("dialog[open]")')
            return js('return document.querySelector("dialog p").textContent')
        def cancel():
            js('document.querySelector("dialog button").click(); return true')
            wait('return !document.querySelector("dialog")')
        js(take+'.focus(); return true')
        assert '2026-01-01' in dialog(take)
        assert js('return document.querySelector("dialog button[type=submit]").textContent')=='Replace oldest'
        cancel()
        assert posted==[], posted
        assert js('return document.activeElement === '+take)
        # A double click asks once.
        js('const b = '+take+'; b.click(); b.click(); return true')
        wait('return !!document.querySelector("dialog[open]")')
        assert js('return document.querySelectorAll("dialog").length')==1
        cancel()
        dialog(take)
        js('document.querySelector("dialog button[type=submit]").click(); return true')
        wait('return document.querySelector("#status").textContent === "Backup created."')
        assert posted==[('/ui/api/snapshots/shell?prune=20260101T120000Z',None)], posted

        # Wipe home at the limit: a message, no dialog and no request.
        posted.clear()
        js('document.querySelector("[data-session=desktop] .danger-zone button").click(); return true')
        wait('return document.querySelector("#status").textContent.startsWith("Cannot wipe")')
        assert posted==[] and not js('return !!document.querySelector("dialog")'), posted

        # After a wipe, successful or not, the backups and their count are current.
        meta='document.querySelector("#backups .home-head .meta").textContent'
        for failed in (False,True):
            posted.clear();state.update(snapshots=old[1:],after_wipe=old,conflict=failed);load()
            wait('return !!document.querySelector("[data-session=desktop] .danger-zone button") && !!document.querySelector("#backups .home-head")')
            assert js('return '+meta)=='2 of 3 backups'
            dialog('document.querySelector("[data-session=desktop] .danger-zone button")')
            js('document.querySelector("dialog button[type=submit]").click(); return true')
            wait('return '+meta+' === "3 of 3 backups"')
            wait('return document.querySelector("#status").textContent'+('=== "limit"' if failed else '.startsWith("Wiped ")'))
        state.update(after_wipe=None,conflict=False)

        # A double click below the limit makes one backup.
        posted.clear();state.update(snapshots=old[1:]);load()
        wait('return !!document.querySelector("#backups .home-head")')
        js('const b = '+take+'; b.click(); b.click(); return true')
        wait('return document.querySelector("#status").textContent === "Backup created."')
        time.sleep(.3)
        assert posted==[('/ui/api/snapshots/shell',None)], posted

        # Below the limit there is no question; a 409 reloads and says what to do.
        posted.clear();state.update(snapshots=old[1:],conflict=True);load()
        wait('return !!document.querySelector("#backups .home-head")')
        js(take+'.click(); return true')
        wait('return document.querySelector("#status").textContent.startsWith("No backup was made.")')
        assert posted==[('/ui/api/snapshots/shell',None)], posted
        state['conflict']=False

        # Remove says what is deleted and what stays.
        text=dialog('document.querySelectorAll("[data-session=desktop] .action-row button")[1]')
        assert 'Your home folder and backups stay.' in text and text.endswith('It starts again when you use it next.'), text
        cancel()
        assert dialog('document.querySelectorAll("[data-session=terminal] .action-row button")[1]').endswith('All its files are deleted.')
        cancel()
        state.update(snapshots=[],home_remove=False)
        print('PASS Firefox '+('dark' if dark else 'light')+': dialogs, Escape/focus restoration, no sharing controls, automatic start, entitlements form, network policy hint, backup limit, reload after wipe, single backup on double click, Remove texts',flush=True)
        command('Marionette:Quit',dict(flags=['eForceQuit']))
    finally:
        browser.terminate()
        try:browser.wait(timeout=5)
        except subprocess.TimeoutExpired:browser.kill();browser.wait()
server.shutdown()
