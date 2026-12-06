// muzi — the one script for every page. No dependencies.
(function () {
  'use strict';

  function $(sel, root) { return (root || document).querySelector(sel); }
  function $$(sel, root) { return Array.prototype.slice.call((root || document).querySelectorAll(sel)); }

  function isTyping(el) {
    return el && (el.tagName === 'INPUT' || el.tagName === 'TEXTAREA' || el.tagName === 'SELECT' || el.isContentEditable);
  }

  // CSRF token for this session, set by the server in a script-readable cookie
  function csrf() {
    var m = document.cookie.match(/(?:^|;\s*)csrf_token=([^;]+)/);
    return m ? decodeURIComponent(m[1]) : '';
  }
  window.muziCSRF = csrf;

  // every POST form carries the token as a field
  $$('form').forEach(function (form) {
    if ((form.getAttribute('method') || '').toLowerCase() !== 'post') return;
    var field = document.createElement('input');
    field.type = 'hidden';
    field.name = 'csrf_token';
    field.value = csrf();
    form.appendChild(field);
  });

  function request(method, url, body) {
    var headers = { 'X-CSRF-Token': csrf() };
    if (body) headers['Content-Type'] = 'application/json';
    return fetch(url, {
      method: method,
      headers: headers,
      body: body ? JSON.stringify(body) : undefined
    }).then(function (res) {
      if (!res.ok) {
        return res.text().then(function (t) {
          var err = new Error(t || res.statusText);
          err.status = res.status;
          throw err;
        });
      }
      return res;
    });
  }

  // ---------- command palette ----------

  var palette = $('#palette');
  var paletteInput = $('#paletteInput');
  var paletteResults = $('#paletteResults');
  var active = -1;
  var searchTimer = null;
  var searchSeq = 0;

  function openPalette() {
    if (!palette) return;
    palette.hidden = false;
    paletteInput.value = '';
    renderResults(null);
    paletteInput.focus();
  }

  function closePalette() {
    if (palette && !palette.hidden) palette.hidden = true;
  }

  function setActive(i) {
    var items = $$('a', paletteResults);
    if (!items.length) return;
    active = (i + items.length) % items.length;
    items.forEach(function (a, n) {
      a.classList.toggle('active', n === active);
      a.setAttribute('aria-selected', n === active ? 'true' : 'false');
    });
    items[active].scrollIntoView({ block: 'nearest' });
  }

  // built with DOM APIs, never innerHTML, since names are user data
  function renderResults(results) {
    paletteResults.textContent = '';
    active = -1;
    if (results === null) return;
    if (!results.length) {
      var empty = document.createElement('li');
      empty.className = 'palette-empty';
      empty.textContent = 'Nothing matches that.';
      paletteResults.appendChild(empty);
      return;
    }
    results.slice(0, 12).forEach(function (r) {
      var li = document.createElement('li');
      var a = document.createElement('a');
      a.href = r.url;
      a.setAttribute('role', 'option');

      var type = document.createElement('span');
      type.className = 'type';
      type.textContent = r.type;

      var name = document.createElement('span');
      name.className = 'name';
      name.textContent = r.name;
      if (r.artist) {
        var by = document.createElement('small');
        by.textContent = r.artist;
        name.appendChild(by);
      }

      var count = document.createElement('span');
      count.className = 'count';
      count.textContent = Number(r.count).toLocaleString() + ' plays';

      a.appendChild(type);
      a.appendChild(name);
      a.appendChild(count);
      a.addEventListener('mousemove', function () {
        setActive($$('a', paletteResults).indexOf(a));
      });
      li.appendChild(a);
      paletteResults.appendChild(li);
    });
    setActive(0);
  }

  if (palette) {
    var trigger = $('#searchTrigger');
    if (trigger) trigger.addEventListener('click', openPalette);

    palette.addEventListener('mousedown', function (e) {
      if (e.target === palette) closePalette();
    });

    paletteInput.addEventListener('input', function () {
      var q = paletteInput.value.trim();
      clearTimeout(searchTimer);
      if (!q) { renderResults(null); return; }
      searchTimer = setTimeout(function () {
        var seq = ++searchSeq;
        fetch('/search?q=' + encodeURIComponent(q))
          .then(function (res) { return res.ok ? res.json() : []; })
          .then(function (results) {
            if (seq === searchSeq) renderResults(results || []);
          })
          .catch(function () {});
      }, 120);
    });

    paletteInput.addEventListener('keydown', function (e) {
      if (e.key === 'ArrowDown') { e.preventDefault(); setActive(active + 1); }
      else if (e.key === 'ArrowUp') { e.preventDefault(); setActive(active - 1); }
      else if (e.key === 'Enter') {
        var items = $$('a', paletteResults);
        if (items[active]) { e.preventDefault(); window.location.href = items[active].href; }
      }
    });
  }

  // ---------- global keys ----------

  document.addEventListener('keydown', function (e) {
    if ((e.metaKey || e.ctrlKey) && e.key.toLowerCase() === 'k') {
      e.preventDefault();
      if (palette && palette.hidden) openPalette(); else closePalette();
    } else if (e.key === '/' && !isTyping(e.target)) {
      e.preventDefault();
      openPalette();
    } else if (e.key === 'Escape') {
      closePalette();
      window.closeEditModal();
      $$('details.range[open]').forEach(function (d) { d.open = false; });
    }
  });

  // ---------- edit modal ----------

  window.openEditModal = function () {
    var modal = $('#editModal');
    if (!modal) return;
    modal.style.display = 'flex';
    var first = $('input, textarea', modal);
    if (first) first.focus();
  };

  window.closeEditModal = function () {
    var modal = $('#editModal');
    if (modal) modal.style.display = 'none';
  };

  var editModal = $('#editModal');
  if (editModal) {
    editModal.addEventListener('mousedown', function (e) {
      if (e.target === editModal) window.closeEditModal();
    });
  }

  var editForm = $('#editForm');
  var mergePrompt = $('#mergePrompt');
  function plays(n) { return n + (n === 1 ? ' play' : ' plays'); }

  // merge is set once the user has chosen which of two same-named artists to keep
  function saveEdit(merge) {
    var entity = editForm.dataset.entity;
    var data = {};
    $$('input, textarea', editForm).forEach(function (el) {
      if (el.name && !el.hasAttribute('data-image-link')) data[el.name] = el.value;
    });
    if (merge) data.merge = merge;
    request('PATCH', '/api/' + entity + '/' + editForm.dataset.id + '/batch', data)
      .then(function (res) { return res.json(); })
      .then(function (r) {
        // a renamed song or artist lives at a new URL
        if (entity === 'song' && r.artist && r.title && r.username) {
          window.location.href = '/profile/' + r.username + '/song/' +
            encodeURIComponent(r.artist) + '/' + encodeURIComponent(r.title);
        } else if (entity === 'artist' && r.name && r.username) {
          window.location.href = '/profile/' + r.username + '/artist/' + encodeURIComponent(r.name);
        } else if (entity === 'album' && r.artist && r.title && r.username) {
          window.location.href = '/profile/' + r.username + '/album/' +
            encodeURIComponent(r.artist) + '/' + encodeURIComponent(r.title);
        } else {
          window.location.reload();
        }
      })
      .catch(function (err) {
        if (err.status === 409 && mergePrompt) {
          var c = JSON.parse(err.message);
          var dupes = c.duplicates ? ' ' + plays(c.duplicates) + (c.duplicates === 1 ? ' is' : ' are') +
            ' the same listen saved twice and will be removed, keeping one of each.' : '';
          var choices = ['rename'];
          if (c.split) {
            choices = ['split', 'whole'];
            $('#mergeText').textContent = 'That names ' + c.split.length + ' artists: ' +
              c.split.slice(0, -1).join(', ') + ' and ' + c.split[c.split.length - 1] + '. Split this ' +
              'artist into them? Its plays will credit each of them, its songs go to ' + c.split[0] +
              ', and scrobbles still using its name are split the same way.' + dupes;
          } else if (c.conflict) {
            choices = ['this', 'other'];
            $('#mergeText').textContent = '\u201c' + c.conflict.name + '\u201d already exists with ' +
              plays(c.conflict.plays) + ' (this one has ' + plays(c.plays) + '). Merge them? ' +
              ({
                album: 'Their songs and plays are combined under the album you keep, which also keeps its own ' +
                  'cover and IDs, filling in any it lacks from the other.',
                song: 'Their plays are combined under the track you keep, which also keeps its own image and ' +
                  'IDs, filling in any it lacks from the other.'
              }[entity] || 'Their plays, albums and songs are combined under the artist you keep, which also ' +
                'keeps its own image, bio and IDs, filling in any it lacks from the other.') + dupes;
          } else {
            $('#mergeText').textContent = 'This makes some plays match ones already saved.' + dupes;
          }
          $$('[data-merge]', mergePrompt).forEach(function (btn) {
            btn.hidden = choices.indexOf(btn.dataset.merge) < 0;
          });
          mergePrompt.hidden = false;
          return;
        }
        alert('Could not save: ' + err.message);
      });
  }

  if (editForm) {
    editForm.addEventListener('submit', function (e) {
      e.preventDefault();
      // a link typed into the image field is used before the rest is saved
      var link = $('input[data-image-link]', editForm);
      if (link && link.value.trim() && artwork) {
        useImage(artwork, imageFromLink(link.value.trim())).then(function () {
          link.value = '';
          saveEdit();
        });
        return;
      }
      saveEdit();
    });
    // editing the name again drops a pending merge question
    if (editForm.elements.name) {
      editForm.elements.name.addEventListener('input', function () {
        if (mergePrompt) mergePrompt.hidden = true;
      });
    }
  }
  if (mergePrompt) {
    $$('[data-merge]', mergePrompt).forEach(function (btn) {
      btn.addEventListener('click', function () { saveEdit(btn.dataset.merge); });
    });
  }

  // clears a custom image so it's fetched automatically again
  window.resetImage = function (entity, id, field) {
    request('PATCH', '/api/' + entity + '/' + id + '/edit?field=' + field, { value: '' })
      .then(function () { window.location.reload(); })
      .catch(function (err) { alert('Could not reset image: ' + err.message); });
  };

  // ---------- images from a file, the clipboard or a link ----------

  // the image a paste carries, as a file, or a link to one (fetched by the server, since most
  // sites don't let other pages read their images); null if it has neither
  function pastedImage(e) {
    var data = e.clipboardData;
    if (!data) return null;
    var items = data.items || [];
    for (var i = 0; i < items.length; i++) {
      if (items[i].kind === 'file' && items[i].type.indexOf('image/') === 0) {
        return Promise.resolve(items[i].getAsFile());
      }
    }
    var text = data.getData('text').trim();
    return /^https?:\/\/\S+$/i.test(text) ? imageFromLink(text) : null;
  }

  function imageFromLink(link) {
    return request('POST', '/api/fetch-image', { url: link }).then(function (res) { return res.blob(); });
  }
  window.muziPastedImage = pastedImage;
  window.muziImageFromLink = imageFromLink;

  // ---------- artwork (owner only; the hero art is marked .editable-image) ----------

  function uploadImage(target, file) {
    if (file.size > 5 * 1024 * 1024) { alert('Images must be under 5MB.'); return Promise.resolve(); }
    var form = new FormData();
    form.append('file', file, file.name || 'pasted');
    target.style.opacity = '0.5';
    return fetch('/api/upload/image', { method: 'POST', body: form, headers: { 'X-CSRF-Token': csrf() } })
      .then(function (res) {
        if (!res.ok) return res.text().then(function (t) { throw new Error(t); });
        return res.json();
      })
      .then(function (uploaded) {
        var url = '/api/' + target.dataset.entity + '/' + target.dataset.id + '/edit?field=' + target.dataset.field;
        return request('PATCH', url, { value: uploaded.url }).then(function () { return uploaded.url; });
      })
      .then(function (src) {
        var img = document.createElement('img');
        img.src = src;
        img.alt = '';
        target.textContent = '';
        target.appendChild(img);
      })
      .catch(function (err) { alert('Could not update image: ' + err.message); })
      .finally(function () { target.style.opacity = ''; });
  }

  // an image, or a promise of one, for the artwork; a failed link fetch says why
  function useImage(target, image) {
    target.style.opacity = '0.5';
    return Promise.resolve(image)
      .then(function (file) { return uploadImage(target, file); })
      .catch(function (err) {
        target.style.opacity = '';
        alert('Could not use that image: ' + err.message);
      });
  }

  function pickImage(target) {
    var input = document.createElement('input');
    input.type = 'file';
    input.accept = 'image/jpeg,image/png,image/gif,image/webp';
    input.onchange = function () {
      if (input.files[0]) uploadImage(target, input.files[0]);
    };
    input.click();
  }

  var artwork = $('.editable-image');
  $$('.editable-image').forEach(function (el) {
    el.addEventListener('click', function () { pickImage(el); });
    el.addEventListener('keydown', function (e) {
      if (e.key === 'Enter' || e.key === ' ') { e.preventDefault(); pickImage(el); }
    });
  });
  if (artwork) {
    // pasting an image or a link anywhere but a text field sets the artwork
    document.addEventListener('paste', function (e) {
      if (isTyping(e.target)) return;
      var image = pastedImage(e);
      if (!image) return;
      e.preventDefault();
      useImage(artwork, image);
    });
    // the edit form's image field takes a pasted image or link, or a typed link on Enter
    $$('input[data-image-link]').forEach(function (input) {
      function done() { input.value = ''; }
      input.addEventListener('paste', function (e) {
        var image = pastedImage(e);
        if (!image) return;
        e.preventDefault();
        useImage(artwork, image).then(done);
      });
      input.addEventListener('keydown', function (e) {
        if (e.key !== 'Enter' || !input.value.trim()) return;
        e.preventDefault();
        useImage(artwork, imageFromLink(input.value.trim())).then(done);
      });
    });
  }

  // ---------- selecting plays to edit or delete (owner only) ----------

  var selectBar = $('#selectBar');
  if (selectBar) {
    var boxes = $$('.scrobble-checkbox');
    var batchModal = $('#batchEditModal');
    var batchForm = $('#batchEditForm');

    function selectedIds() {
      return boxes.filter(function (cb) { return cb.checked; }).map(function (cb) { return parseInt(cb.value, 10); });
    }
    function updateSelection() {
      var n = selectedIds().length;
      $('#selectCount').textContent = n + ' selected';
      $('#selectEdit').disabled = n === 0;
      $('#selectDelete').disabled = n === 0;
    }
    function setSelecting(on) {
      document.body.classList.toggle('selecting', on);
      selectBar.hidden = !on;
      $$('[data-select-toggle]').forEach(function (b) {
        if (!selectBar.contains(b)) b.textContent = on ? 'Done' : 'Select';
      });
      if (!on) boxes.forEach(function (cb) { cb.checked = false; });
      updateSelection();
    }

    $$('[data-select-toggle]').forEach(function (b) {
      b.addEventListener('click', function () { setSelecting(!document.body.classList.contains('selecting')); });
    });
    boxes.forEach(function (cb) { cb.addEventListener('change', updateSelection); });
    $('#selectAll').addEventListener('click', function () {
      var all = boxes.every(function (cb) { return cb.checked; });
      boxes.forEach(function (cb) { cb.checked = !all; });
      updateSelection();
    });

    $('#selectDelete').addEventListener('click', function () {
      var ids = selectedIds();
      if (!ids.length || !confirm('Delete ' + plays(ids.length) + '? This cannot be undone.')) return;
      request('POST', '/api/scrobble/delete', ids)
        .then(function () { window.location.reload(); })
        .catch(function (err) { alert('Could not delete: ' + err.message); });
    });

    $('#selectEdit').addEventListener('click', function () {
      batchForm.reset();
      $('#batchEditError').textContent = '';
      $('#batchEditCount').textContent = plays(selectedIds().length);
      batchModal.style.display = 'flex';
      batchForm.elements.song_name.focus();
    });
    function closeBatch() { batchModal.style.display = 'none'; }
    $('#batchEditCancel').addEventListener('click', closeBatch);
    batchModal.addEventListener('mousedown', function (e) { if (e.target === batchModal) closeBatch(); });
    batchModal.addEventListener('keydown', function (e) { if (e.key === 'Escape') closeBatch(); });
    batchForm.elements.clear_album.addEventListener('change', function () {
      batchForm.elements.album_name.disabled = this.checked;
    });

    batchForm.addEventListener('submit', function (e) {
      e.preventDefault();
      var body = { ids: selectedIds() };
      ['song_name', 'artist', 'album_name'].forEach(function (name) {
        var value = batchForm.elements[name].value.trim();
        if (value && !batchForm.elements[name].disabled) body[name] = value;
      });
      if (batchForm.elements.clear_album.checked) body.album_name = '';
      if (Object.keys(body).length === 1) {
        $('#batchEditError').textContent = 'Fill in at least one field.';
        return;
      }
      request('POST', '/api/scrobble/edit', body)
        .then(function (res) { return res.json(); })
        .then(function (r) {
          if (r.skipped) alert(plays(r.updated) + ' updated. ' + plays(r.skipped) + ' skipped because they would duplicate an existing play.');
          window.location.reload();
        })
        .catch(function (err) { $('#batchEditError').textContent = 'Could not save: ' + err.message; });
    });
  }

  // ---------- custom date ranges on profile charts ----------

  $$('.range-form').forEach(function (form) {
    form.addEventListener('submit', function (e) {
      e.preventDefault();
      var prefix = form.dataset.prefix;
      var params = new URLSearchParams(window.location.search);
      params.set(prefix + 'period', 'custom');
      ['start', 'end'].forEach(function (key) {
        var value = form.elements[key].value;
        if (value) params.set(prefix + key, value); else params.delete(prefix + key);
      });
      params.delete('page');
      window.location.href = '?' + params.toString() + '#' + form.dataset.anchor;
    });
  });

  // prefill custom ranges from the URL; older links carry bare dates, which the
  // date-and-time pickers need a time for
  var query = new URLSearchParams(window.location.search);
  $$('.range-form').forEach(function (form) {
    // the server passes the effective settings, which include saved ones the URL doesn't show
    var settings = form.dataset.query !== undefined ? new URLSearchParams(form.dataset.query) : query;
    ['start', 'end'].forEach(function (key) {
      var value = settings.get(form.dataset.prefix + key);
      if (value && /^\d{4}-\d{2}-\d{2}$/.test(value)) value += key === 'start' ? 'T00:00' : 'T23:59';
      if (value) form.elements[key].value = value;
    });
  });

  // ---------- Apple Music import (one request; the server replies with a summary) ----------

  var appleForm = $('#apple-form');
  if (appleForm) {
    var appleStatus = $('#apple-status');
    appleForm.addEventListener('submit', function (e) {
      e.preventDefault();
      var button = appleForm.querySelector('button[type="submit"]');
      button.disabled = true;
      appleStatus.className = 'note';
      appleStatus.style.color = '';
      appleStatus.textContent = 'Uploading and importing…';
      var headers = window.muziCSRF ? { 'X-CSRF-Token': window.muziCSRF() } : {};
      fetch('/import/apple', { method: 'POST', body: new FormData(appleForm), headers: headers })
        .then(function (res) {
          return res.ok ? res.json() : res.text().then(function (t) { throw new Error(t); });
        })
        .then(function (r) {
          var n = function (x) { return Number(x).toLocaleString(); };
          var parts = ['Imported ' + n(r.imported) + ' play' + (r.imported === 1 ? '' : 's') + '.'];
          if (r.already_in_muzi) parts.push(n(r.already_in_muzi) + ' were already in muzi.');
          if (r.no_artist) parts.push(n(r.no_artist) + ' skipped because the export had no artist for them.');
          appleStatus.className = 'note ok';
          appleStatus.textContent = parts.join(' ');
          appleForm.reset();
        })
        .catch(function (err) {
          appleStatus.className = 'note';
          appleStatus.style.color = 'var(--danger)';
          appleStatus.textContent = err.message;
        })
        .finally(function () { button.disabled = false; });
    });
  }

  // ---------- heatmap starts scrolled to today on narrow screens ----------

  $$('[data-scroll-end]').forEach(function (el) { el.scrollLeft = el.scrollWidth; });

  // ---------- move and crop before uploading a profile picture ----------

  var cropper = $('#cropper');
  if (cropper) {
    document.documentElement.classList.add('js');

    var OUTPUT_SIZE = 512;
    var stage = $('#cropStage');
    var cropImg = $('#cropImage');
    var zoomInput = $('#cropZoom');
    var cropError = $('#cropError');
    var saveBtn = $('#cropSave');
    var fileInput = null; // the file field the image came from, if it did
    var cropForm = null;  // the form the cropped image is sent with
    var objectUrl = null;
    // x/y: image's top-left corner relative to the stage, in screen px; scale: screen px per image px
    var st = { x: 0, y: 0, scale: 1, base: 1, w: 0, h: 0 };

    function stageSize() { return stage.clientWidth; }

    // keep the image covering the whole square
    function clamp() {
      var size = stageSize();
      st.x = Math.min(0, Math.max(size - st.w * st.scale, st.x));
      st.y = Math.min(0, Math.max(size - st.h * st.scale, st.y));
    }

    function render() {
      clamp();
      cropImg.style.transform = 'translate(' + st.x + 'px,' + st.y + 'px) scale(' + st.scale + ')';
    }

    // zoom around a point on the stage (defaults to its center)
    function setZoom(zoom, px, py) {
      var size = stageSize();
      zoom = Math.min(Number(zoomInput.max), Math.max(1, zoom));
      if (px === undefined) { px = size / 2; py = size / 2; }
      var ix = (px - st.x) / st.scale;
      var iy = (py - st.y) / st.scale;
      st.scale = st.base * zoom;
      st.x = px - ix * st.scale;
      st.y = py - iy * st.scale;
      zoomInput.value = zoom;
      render();
    }

    function zoomLevel() { return st.scale / st.base; }

    // file: a picked, pasted or downloaded image; input: the file field it came from, if any
    function openCropper(file, form, input) {
      if (!file) return;
      if (file.type.indexOf('image/') !== 0) {
        alert('Please choose an image.');
        if (input) input.value = '';
        return;
      }
      fileInput = input || null;
      cropForm = form;
      if (objectUrl) URL.revokeObjectURL(objectUrl);
      objectUrl = URL.createObjectURL(file);
      cropError.textContent = '';
      cropImg.onload = function () {
        cropper.hidden = false;
        var size = stageSize();
        st.w = cropImg.naturalWidth;
        st.h = cropImg.naturalHeight;
        cropImg.style.width = st.w + 'px';
        cropImg.style.height = st.h + 'px';
        st.base = size / Math.min(st.w, st.h);
        st.scale = st.base;
        st.x = (size - st.w * st.scale) / 2;
        st.y = (size - st.h * st.scale) / 2;
        zoomInput.value = 1;
        render();
        stage.focus();
      };
      cropImg.onerror = function () { alert('That image could not be read.'); closeCropper(); };
      cropImg.src = objectUrl;
    }

    function closeCropper() {
      cropper.hidden = true;
      if (fileInput) fileInput.value = '';
      saveBtn.disabled = false;
      saveBtn.textContent = 'Save picture';
    }

    $$('input[type="file"][data-crop]').forEach(function (input) {
      input.addEventListener('change', function () { openCropper(input.files[0], input.form, input); });
    });

    // an image pasted, or a link pasted or typed (then Enter), into a form's image field, or
    // pasted anywhere outside a text field, is cropped the same way
    var cropLinkInput = $('input[data-crop-link]');
    function cropFrom(image) {
      var form = cropLinkInput.form;
      return Promise.resolve(image)
        .then(function (file) { cropLinkInput.value = ''; openCropper(file, form); })
        .catch(function (err) { alert('Could not use that image: ' + err.message); });
    }
    if (cropLinkInput) {
      cropLinkInput.addEventListener('paste', function (e) {
        var image = window.muziPastedImage(e);
        if (!image) return;
        e.preventDefault();
        cropFrom(image);
      });
      cropLinkInput.addEventListener('keydown', function (e) {
        if (e.key !== 'Enter' || !cropLinkInput.value.trim()) return;
        e.preventDefault();
        cropFrom(window.muziImageFromLink(cropLinkInput.value.trim()));
      });
      document.addEventListener('paste', function (e) {
        if (isTyping(e.target) || !cropper.hidden) return;
        var image = window.muziPastedImage(e);
        if (!image) return;
        e.preventDefault();
        cropFrom(image);
      });
    }

    // drag with mouse, touch or pen; two fingers pinch to zoom
    var pointers = {};
    var pinch = null;
    stage.addEventListener('pointerdown', function (e) {
      stage.setPointerCapture(e.pointerId);
      pointers[e.pointerId] = { x: e.clientX, y: e.clientY };
    });
    stage.addEventListener('pointermove', function (e) {
      var prev = pointers[e.pointerId];
      if (!prev) return;
      var ids = Object.keys(pointers);
      if (ids.length === 2) {
        var other = pointers[ids[0] == e.pointerId ? ids[1] : ids[0]];
        var dist = Math.hypot(e.clientX - other.x, e.clientY - other.y);
        var rect = stage.getBoundingClientRect();
        var mx = (e.clientX + other.x) / 2 - rect.left;
        var my = (e.clientY + other.y) / 2 - rect.top;
        if (pinch) setZoom(zoomLevel() * dist / pinch, mx, my);
        pinch = dist;
      } else {
        st.x += e.clientX - prev.x;
        st.y += e.clientY - prev.y;
        render();
      }
      pointers[e.pointerId] = { x: e.clientX, y: e.clientY };
    });
    function endPointer(e) {
      delete pointers[e.pointerId];
      pinch = null;
    }
    stage.addEventListener('pointerup', endPointer);
    stage.addEventListener('pointercancel', endPointer);

    stage.addEventListener('wheel', function (e) {
      e.preventDefault();
      var rect = stage.getBoundingClientRect();
      setZoom(zoomLevel() * Math.exp(-e.deltaY * 0.0015), e.clientX - rect.left, e.clientY - rect.top);
    }, { passive: false });

    zoomInput.addEventListener('input', function () { setZoom(Number(zoomInput.value)); });

    stage.addEventListener('keydown', function (e) {
      var step = e.shiftKey ? 40 : 10;
      if (e.key === 'ArrowLeft') st.x += step;
      else if (e.key === 'ArrowRight') st.x -= step;
      else if (e.key === 'ArrowUp') st.y += step;
      else if (e.key === 'ArrowDown') st.y -= step;
      else if (e.key === '+' || e.key === '=') { setZoom(zoomLevel() * 1.1); e.preventDefault(); return; }
      else if (e.key === '-') { setZoom(zoomLevel() / 1.1); e.preventDefault(); return; }
      else return;
      e.preventDefault();
      render();
    });

    cropper.addEventListener('keydown', function (e) {
      if (e.key === 'Escape') { e.stopPropagation(); closeCropper(); }
    });
    cropper.addEventListener('mousedown', function (e) { if (e.target === cropper) closeCropper(); });
    $('#cropCancel').addEventListener('click', closeCropper);

    saveBtn.addEventListener('click', function () {
      var size = stageSize();
      var canvas = document.createElement('canvas');
      canvas.width = canvas.height = OUTPUT_SIZE;
      canvas.getContext('2d').drawImage(cropImg,
        -st.x / st.scale, -st.y / st.scale, size / st.scale, size / st.scale,
        0, 0, OUTPUT_SIZE, OUTPUT_SIZE);

      saveBtn.disabled = true;
      saveBtn.textContent = 'Saving…';
      // WebP where supported; browsers without it fall back to PNG, which the server also accepts
      canvas.toBlob(function (blob) {
        if (!blob) { cropError.textContent = 'Could not crop that image.'; saveBtn.disabled = false; return; }
        var form = new FormData();
        form.append('file', blob, blob.type === 'image/webp' ? 'avatar.webp' : 'avatar.png');
        fetch(cropForm.action, { method: 'POST', body: form, headers: { 'X-CSRF-Token': csrf() } })
          .then(function (res) {
            if (!res.ok) throw new Error(res.statusText);
            // the server redirects back to settings, with pfp_error set if it rejected the image
            window.location.href = res.url;
          })
          .catch(function (err) {
            cropError.textContent = 'Upload failed: ' + err.message;
            saveBtn.disabled = false;
            saveBtn.textContent = 'Save picture';
          });
      }, 'image/webp', 0.9);
    });
  }

  // ---------- grid maker: save or copy the collage as a PNG ----------

  var collage = $('#collage');
  if (collage) {
    var gridStatus = $('#gridStatus');
    var gridButtons = [$('#gridSave'), $('#gridCopy')];
    var SERIF = '"Iowan Old Style", "Palatino Linotype", Palatino, Georgia, serif';
    var SANS = 'system-ui, -apple-system, "Segoe UI", Roboto, sans-serif';

    function setGridStatus(text, kind) {
      gridStatus.textContent = text;
      gridStatus.className = 'grid-status' + (kind ? ' ' + kind : '');
    }

    function busy(on) {
      gridButtons.forEach(function (b) { if (b) b.disabled = on; });
    }

    function whenLoaded(img) {
      if (img.complete) return Promise.resolve();
      return new Promise(function (resolve) {
        img.addEventListener('load', resolve, { once: true });
        img.addEventListener('error', resolve, { once: true });
      });
    }

    // shortens text with an ellipsis to fit a width
    function fit(ctx, text, width) {
      if (ctx.measureText(text).width <= width) return text;
      while (text.length > 1 && ctx.measureText(text + '…').width > width) text = text.slice(0, -1);
      return text + '…';
    }

    function drawCell(ctx, cell, x, y, tile, names) {
      if (cell.classList.contains('collage-empty')) {
        ctx.fillStyle = '#090a08';
        ctx.fillRect(x, y, tile, tile);
        return;
      }
      var img = cell.querySelector('img');
      if (img && img.naturalWidth) {
        // crop to a centered square, like object-fit: cover
        var side = Math.min(img.naturalWidth, img.naturalHeight);
        ctx.drawImage(img, (img.naturalWidth - side) / 2, (img.naturalHeight - side) / 2, side, side, x, y, tile, tile);
      } else {
        var h = cell.dataset.hue;
        var bg = ctx.createRadialGradient(x + tile * 0.2, y + tile * 0.1, 0, x + tile * 0.2, y + tile * 0.1, tile * 1.2);
        bg.addColorStop(0, 'hsl(' + h + ' 45% 32%)');
        bg.addColorStop(1, 'hsl(' + h + ' 25% 12%)');
        ctx.fillStyle = bg;
        ctx.fillRect(x, y, tile, tile);
        ctx.fillStyle = 'hsl(' + h + ' 60% 82%)';
        ctx.font = 'italic ' + Math.round(tile * 0.44) + 'px ' + SERIF;
        ctx.textAlign = 'center';
        ctx.textBaseline = 'middle';
        ctx.fillText(cell.dataset.initial, x + tile / 2, y + tile / 2);
      }

      if (names) {
        var shade = ctx.createLinearGradient(0, y + tile * 0.5, 0, y + tile);
        shade.addColorStop(0, 'rgba(0,0,0,0)');
        shade.addColorStop(1, 'rgba(0,0,0,0.85)');
        ctx.fillStyle = shade;
        ctx.fillRect(x, y + tile * 0.5, tile, tile * 0.5);

        var pad = tile * 0.07;
        var size = Math.max(11, Math.round(tile * 0.075));
        var lines = [[cell.dataset.name, '600 ' + size + 'px ' + SANS, '#fff']];
        if (cell.dataset.sub) lines.push([cell.dataset.sub, size * 0.85 + 'px ' + SANS, 'rgba(255,255,255,0.75)']);
        lines.push([cell.dataset.plays, size * 0.8 + 'px ' + SANS, 'rgba(255,255,255,0.6)']);
        ctx.textAlign = 'left';
        ctx.textBaseline = 'alphabetic';
        var ly = y + tile - pad;
        for (var i = lines.length - 1; i >= 0; i--) {
          ctx.font = lines[i][1];
          ctx.fillStyle = lines[i][2];
          ctx.fillText(fit(ctx, lines[i][0], tile - pad * 2), x + pad, ly);
          ly -= size * 1.25;
        }
      }
    }

    function renderGrid() {
      var n = Number(collage.dataset.size);
      var tile = Math.min(640, Math.floor(3000 / n));
      var names = collage.dataset.names === 'true';
      var cells = $$('.collage-cell', collage);
      var imgs = $$('img', collage);

      return Promise.all(imgs.map(whenLoaded)).then(function () {
        var canvas = document.createElement('canvas');
        canvas.width = canvas.height = n * tile;
        var ctx = canvas.getContext('2d');
        ctx.fillStyle = '#0d0e0c';
        ctx.fillRect(0, 0, canvas.width, canvas.height);
        cells.forEach(function (cell, i) {
          drawCell(ctx, cell, (i % n) * tile, Math.floor(i / n) * tile, tile, names);
        });
        return new Promise(function (resolve, reject) {
          try {
            canvas.toBlob(function (blob) {
              if (blob) resolve(blob); else reject(new Error('could not render the image'));
            }, 'image/png');
          } catch (err) {
            // an image served without CORS headers taints the canvas
            reject(new Error('an image could not be exported (its host blocks it)'));
          }
        });
      });
    }

    $('#gridSave').addEventListener('click', function () {
      busy(true);
      setGridStatus('Rendering…');
      renderGrid()
        .then(function (blob) {
          var link = document.createElement('a');
          link.href = URL.createObjectURL(blob);
          link.download = collage.dataset.filename;
          document.body.appendChild(link);
          link.click();
          link.remove();
          setTimeout(function () { URL.revokeObjectURL(link.href); }, 10000);
          setGridStatus('Saved ' + collage.dataset.filename, 'ok');
        })
        .catch(function (err) { setGridStatus('Could not save: ' + err.message, 'error'); })
        .finally(function () { busy(false); });
    });

    $('#gridCopy').addEventListener('click', function () {
      if (!window.isSecureContext || !navigator.clipboard || !window.ClipboardItem) {
        setGridStatus('Copying images needs HTTPS or localhost; use Save image instead.', 'error');
        return;
      }
      busy(true);
      setGridStatus('Rendering…');
      // pass the pending blob straight to the clipboard so Safari keeps the click's permission
      navigator.clipboard.write([new ClipboardItem({ 'image/png': renderGrid() })])
        .then(function () { setGridStatus('Copied to clipboard', 'ok'); })
        .catch(function (err) { setGridStatus('Could not copy: ' + err.message, 'error'); })
        .finally(function () { busy(false); });
    });
  }

  // ---------- timezone picker: suggest IANA names and offer the browser's zone ----------

  var tzInput = $('#timezoneInput');
  if (tzInput) {
    var list = $('#timezones');
    if (Intl.supportedValuesOf) {
      Intl.supportedValuesOf('timeZone').forEach(function (zone) {
        var opt = document.createElement('option');
        opt.value = zone;
        list.appendChild(opt);
      });
    }
    var detected = Intl.DateTimeFormat().resolvedOptions().timeZone;
    var detectBtn = $('#detectTimezone');
    if (detected && detected !== tzInput.value) {
      detectBtn.textContent = 'Use ' + detected;
      detectBtn.hidden = false;
      detectBtn.addEventListener('click', function () {
        tzInput.value = detected;
        tzInput.form.requestSubmit ? tzInput.form.requestSubmit() : tzInput.form.submit();
      });
    }
  }

  // ---------- settings tabs ----------

  var tabs = $$('.tab-button');
  function showTab(name, push) {
    var panel = document.getElementById(name);
    if (!panel || !panel.classList.contains('tab-panel')) return;
    tabs.forEach(function (b) { b.classList.toggle('active', b.dataset.tab === name); });
    $$('.tab-panel').forEach(function (p) { p.classList.toggle('active', p === panel); });
    if (push) {
      var url = new URL(window.location);
      url.searchParams.set('tab', name);
      history.replaceState(null, '', url);
    }
  }
  tabs.forEach(function (b) {
    b.addEventListener('click', function () { showTab(b.dataset.tab, true); });
  });
  if (query.get('tab')) showTab(query.get('tab'), false);
})();
