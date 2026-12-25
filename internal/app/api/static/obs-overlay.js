// OBS overlay page glue for overlay-v2 (see adr/overlay-v2.md). The playback
// engine (tracks, karaoke, audio scheduling) lives in overlay-player.js; this
// file owns the two websockets, the character/prompt images and the hotkeys.
//
// Two websockets: /ws (JSON control: track_meta, skip, snapshot, images,
// clean, reload, ping + client actions) and /ws-audio (binary frames). Any
// socket loss = full reset of both sockets and all state.

let audioContext;
let token = "";
let currentToken = "";
let isCapturingToken = false;

const startKey = '0';
const endKey = '1';
const skipKey = '2';
const showImagesKey = '3';

let skipHandler = null;
let showImagesHandler = null;

document.documentElement.addEventListener('click', () => {
    if (audioContext && audioContext.state === 'suspended') {
        audioContext.resume();
    }
});

window.addEventListener('keydown', (event) => {
    const key = event.key;

    if (key === skipKey) {
        if (skipHandler) skipHandler();
        return;
    }
    if (key === showImagesKey) {
        if (showImagesHandler) showImagesHandler();
        return;
    }
    if (key === startKey) {
        currentToken = "";
        isCapturingToken = true;
        return;
    }
    if (key === endKey) {
        if (isCapturingToken) {
            isCapturingToken = false;
            token = currentToken;
            console.log('Token captured');
        }
        return;
    }
    if (isCapturingToken && key.length === 1) {
        currentToken += key;
    }
});

function base64ToArrayBuffer(base64) {
    const binaryString = window.atob(base64);
    const bytes = new Uint8Array(binaryString.length);
    for (let i = 0; i < binaryString.length; i++) {
        bytes[i] = binaryString.charCodeAt(i);
    }
    return bytes.buffer;
}

async function pageReady() {
    audioContext = new (window.AudioContext || window.webkitAudioContext)();

    const player = new OverlayPlayer({
        audioContext: audioContext,
        cardEl: document.getElementById('caption_card'),
        windowEl: document.getElementById('caption_window'),
        textEl: document.getElementById('caption_text'),
    });

    const charAnchor = document.getElementById('char_anchor');
    const charImg = document.getElementById('char_image');
    const imagesContainer = document.getElementById('images_container');
    const decoder = new TextDecoder('utf-8');

    let controlWs = null;
    let audioWs = null;
    let resetting = false;
    let watchdogTimer = null;
    let lastControlAt = 0;
    let lastAudioAt = 0;
    const silentLimitMs = 15000;

    let showImages = false;
    let currentImageURLs = [];
    // msg_id set mirroring pendingSkips: show/hide clicks can land while the
    // message isn't audibly playing yet, so intent is remembered and applied
    // when its track activates (reset clears, snapshot restores)
    const shownImages = new Set();

    function setCharImage(url) {
        showImages = false;
        if (!url || url.length <= 1) {
            charImg.classList.remove('visible');
            currentImageURLs = [];
            renderPromptImages();
            return;
        }
        renderPromptImages();
        charImg.src = sizedURL(url, charImg);
        charImg.classList.add('visible');
    }

    // Local images are served fitted to the element's real box, so a 4K
    // upload doesn't travel in full to a 1080p source; the server snaps each
    // side to a ladder, so nearby sources share one rendition
    function sizedURL(raw, el) {
        if (!raw.startsWith('/')) return raw;
        const cs = getComputedStyle(el);
        const h = parseFloat(cs.height) || window.innerHeight * 0.7;
        const w = parseFloat(cs.maxWidth) || window.innerWidth * 0.42;
        return fitURL(raw, w, h);
    }

    function fitURL(raw, w, h) {
        const dpr = window.devicePixelRatio || 1;
        return raw + (raw.includes('?') ? '&' : '?') + 'w=' + Math.ceil(w * dpr) + '&h=' + Math.ceil(h * dpr);
    }

    function renderPromptImages() {
        imagesContainer.replaceChildren();
        imagesContainer.classList.remove('two-col');
        if (!showImages || currentImageURLs.length === 0) {
            imagesContainer.style.display = 'none';
            return;
        }
        const twoCol = currentImageURLs.length >= 3;
        imagesContainer.classList.toggle('two-col', twoCol);
        const slots = [];
        for (const raw of currentImageURLs) {
            const slot = document.createElement('div');
            slot.className = 'img_slot';
            const img = document.createElement('img');
            slot.appendChild(img);
            imagesContainer.appendChild(slot);
            slots.push({ slot, img, raw });
        }
        if (twoCol && currentImageURLs.length % 2 === 1) {
            slots[slots.length - 1].slot.classList.add('span-2');
        }
        imagesContainer.style.display = 'grid';
        // src is set after layout so each slot's real on-screen box can pick
        // the fetch size — stored images can be 4K, the box rarely is
        for (const { slot, img, raw } of slots) {
            let src = raw.startsWith('http') ? raw : (window.location.origin + raw);
            if (!raw.startsWith('http')) {
                const rect = slot.getBoundingClientRect();
                if (rect.width >= 64 && rect.height >= 64) src = fitURL(src, rect.width, rect.height);
            }
            img.src = src;
        }
    }

    function clearStage() {
        player.clearCaption();
        setCharImage("");
        currentImageURLs = [];
        showImages = false;
        renderPromptImages();
    }

    // voice pulse: character breathes with the output level, capped at 5%.
    // Pauses rAF while idle so the OBS browser source does no work between tracks.
    let pulse = 1;
    let pulseRaf = 0;
    function pulseLoop() {
        pulseRaf = 0;
        const playing = player.isPlaying();
        const target = playing ? (1 + Math.min(player.level() * 0.2, 0.05)) : 1;
        pulse += (target - pulse) * 0.3;
        if (!playing && Math.abs(pulse - 1) < 0.0005) {
            pulse = 1;
            charAnchor.style.setProperty('--pulse', '1');
            return;
        }
        charAnchor.style.setProperty('--pulse', pulse.toFixed(4));
        pulseRaf = requestAnimationFrame(pulseLoop);
    }
    function startPulse() {
        if (!pulseRaf) pulseRaf = requestAnimationFrame(pulseLoop);
    }

    // a track activating is the sync point where remembered intent wins over
    // whatever the earlier prompt_image baseline said
    player.onTrackActivated = (msgId) => {
        startPulse();
        const shouldShow = shownImages.has(msgId);
        if (shouldShow !== showImages) {
            showImages = shouldShow;
            renderPromptImages();
        }
    };

    function handleControlEvent(msg) {
        const dataStr = decoder.decode(base64ToArrayBuffer(msg.data));

        switch (msg.type) {
            case 'track_meta': {
                try {
                    const meta = JSON.parse(dataStr);
                    player.registerMeta(meta.track_id, meta.msg_id);
                } catch (e) { }
                break;
            }
            case 'snapshot': {
                try {
                    const snap = JSON.parse(dataStr);
                    player.addPendingSkips(snap.skipped);
                    for (const id of snap.shown_images || []) shownImages.add(id);
                } catch (e) { }
                break;
            }
            case 'skip': {
                let msgId = dataStr;
                let wipe = true;
                try {
                    const payload = JSON.parse(dataStr);
                    if (payload && payload.msg_id) {
                        msgId = payload.msg_id;
                        wipe = payload.current !== false;
                    }
                } catch (e) { }
                if (player.skip(msgId, wipe)) {
                    setCharImage("");
                }
                break;
            }
            case 'clean':
                clearStage();
                break;
            case 'reload':
                location.reload();
                break;
            case 'image':
                setCharImage(dataStr);
                break;
            case 'prompt_image': {
                try {
                    const payload = JSON.parse(dataStr);
                    currentImageURLs = Array.isArray(payload.image_ids) ? payload.image_ids.map(id => `/images/${id}`) : [];
                    showImages = !!payload.show_images;
                    if (payload.msg_id) {
                        if (showImages) shownImages.add(payload.msg_id);
                        else shownImages.delete(payload.msg_id);
                    }
                    renderPromptImages();
                } catch (e) {
                    console.error('failed to parse prompt_image payload', e);
                }
                break;
            }
            case 'show_images':
                shownImages.add(dataStr);
                if (player.activeMsgId() === dataStr) {
                    showImages = true;
                    renderPromptImages();
                }
                break;
            case 'hide_images':
                shownImages.delete(dataStr);
                if (player.activeMsgId() === dataStr) {
                    showImages = false;
                    renderPromptImages();
                }
                break;
            case 'ping':
                break;
            default:
                // unknown types are future protocol: ignore silently
                break;
        }
    }

    function detachAndClose(sock) {
        if (!sock) return;
        // Chromium can take up to 60s to fire onclose on a half-open socket,
        // which would otherwise reset the newly established reconnect.
        sock.onopen = null;
        sock.onmessage = null;
        sock.onerror = null;
        sock.onclose = null;
        try { sock.close(); } catch (e) { }
    }

    function fullReset() {
        if (resetting) return;
        resetting = true;

        clearInterval(watchdogTimer);
        watchdogTimer = null;

        player.reset();
        shownImages.clear();
        clearStage();

        skipHandler = null;
        showImagesHandler = null;

        detachAndClose(controlWs);
        detachAndClose(audioWs);
        controlWs = null;
        audioWs = null;

        setTimeout(() => {
            resetting = false;
            connect();
        }, 1000);
    }

    function connect() {
        const base = `wss://${window.location.host}`;
        const path = window.location.pathname;

        const now = Date.now();
        lastControlAt = now;
        lastAudioAt = now;
        clearInterval(watchdogTimer);
        watchdogTimer = setInterval(() => {
            if (resetting) return;
            const t = Date.now();
            if (t - lastControlAt > silentLimitMs || t - lastAudioAt > silentLimitMs) {
                console.warn('overlay socket silent timeout, resetting');
                fullReset();
            }
        }, 3000);

        controlWs = new WebSocket(`${base}/ws${path}`);
        controlWs.binaryType = 'arraybuffer';

        controlWs.onopen = () => {
            lastControlAt = Date.now();
            console.log('control socket open');
            // msg_id pins the action to what is audibly playing: the server's
            // notion of "current" can already be the next message while the
            // overlay still speaks this one
            skipHandler = () => {
                controlWs.send(JSON.stringify({ action: 'skip', token: token, msg_id: player.activeMsgId() || '' }));
            };
            showImagesHandler = () => {
                controlWs.send(JSON.stringify({ action: 'show_images', token: token, msg_id: player.activeMsgId() || '' }));
            };
        };
        controlWs.onmessage = (event) => {
            lastControlAt = Date.now();
            try {
                const decoded = decoder.decode(new Uint8Array(event.data));
                handleControlEvent(JSON.parse(decoded));
            } catch (e) {
                console.error('bad control message', e);
            }
        };
        controlWs.onerror = () => { try { controlWs.close(); } catch (e) { } };
        controlWs.onclose = () => {
            console.log('control socket closed, resetting');
            fullReset();
        };

        audioWs = new WebSocket(`${base}/ws-audio${path}`);
        audioWs.binaryType = 'arraybuffer';

        audioWs.onopen = () => {
            lastAudioAt = Date.now();
            console.log('audio socket open');
        };
        audioWs.onmessage = (event) => {
            lastAudioAt = Date.now();
            try {
                player.handleFrame(event.data);
            } catch (e) {
                console.error('bad audio frame', e);
            }
        };
        audioWs.onerror = () => { try { audioWs.close(); } catch (e) { } };
        audioWs.onclose = () => {
            console.log('audio socket closed, resetting');
            fullReset();
        };
    }

    connect();
}
