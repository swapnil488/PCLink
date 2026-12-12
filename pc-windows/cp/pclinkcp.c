/*
 * PC Link credential provider (PCLinkCP.dll)
 *
 * Adds a "PC Link" tile to the Windows lock screen. While the PC is locked it
 * listens on the named pipe \\.\pipe\PCLinkUnlock (writable only by SYSTEM and
 * interactive users, local clients only). PCLink.exe, running in the locked
 * user's session, writes the user's credentials there after the phone has
 * verified its owner (fingerprint / face / PIN) and sent a signed unlock
 * command. The tile then signs in automatically, exactly like typing the
 * password. Windows checks the credentials; the normal password/PIN tiles
 * stay available.
 *
 * Only the unlock scenario (CPUS_UNLOCK_WORKSTATION) is handled.
 *
 * Build: x86_64-w64-mingw32-gcc -O2 -shared -o PCLinkCP.dll pclinkcp.c pclinkcp.def \
 *        -lole32 -luuid -lsecur32 -ladvapi32 -lshlwapi -static-libgcc
 */
#define COBJMACROS
#define INITGUID
#define UNICODE
#define _UNICODE
#define WIN32_NO_STATUS
#include <windows.h>
#undef WIN32_NO_STATUS
#include <ntstatus.h>
#include <initguid.h>
#include <credentialprovider.h>
#define SECURITY_WIN32
#include <security.h>
#include <ntsecapi.h>
#include <sddl.h>
#include <shlwapi.h>
#include <wchar.h>

/* {6F3C2E1A-8B5D-4C7E-9A21-3D4F5B6C7E81} */
DEFINE_GUID(CLSID_PCLinkCP, 0x6f3c2e1a, 0x8b5d, 0x4c7e, 0x9a, 0x21, 0x3d, 0x4f, 0x5b, 0x6c, 0x7e, 0x81);

#define PIPE_NAME L"\\\\.\\pipe\\PCLinkUnlock"
#define MAX_FIELD 512

static LONG g_dllRefs = 0;
static HINSTANCE g_hinst = NULL;

enum { FI_TITLE = 0, FI_SUBTITLE = 1, FI_COUNT = 2 };
static const WCHAR *k_title = L"PC Link";
static const WCHAR *k_subtitle = L"Unlock from your phone";

/* ------------------------------------------------------------------ provider/credential objects */

typedef struct Provider Provider;

typedef struct Credential {
    ICredentialProviderCredential iface;
    LONG refs;
    Provider *provider; /* not ref-counted: provider owns the credential */
} Credential;

struct Provider {
    ICredentialProvider iface;
    LONG refs;
    CREDENTIAL_PROVIDER_USAGE_SCENARIO cpus;
    Credential *cred;
    ICredentialProviderEvents *events;
    UINT_PTR adviseContext;
    CRITICAL_SECTION lock;
    BOOL ready;            /* credentials received from PCLink.exe */
    WCHAR domain[MAX_FIELD];
    WCHAR user[MAX_FIELD];
    WCHAR pass[MAX_FIELD];
    HANDLE thread;
    HANDLE stopEvent;
    WCHAR status[256];
};

static void provider_clear_creds(Provider *p) {
    EnterCriticalSection(&p->lock);
    SecureZeroMemory(p->domain, sizeof(p->domain));
    SecureZeroMemory(p->user, sizeof(p->user));
    SecureZeroMemory(p->pass, sizeof(p->pass));
    p->ready = FALSE;
    LeaveCriticalSection(&p->lock);
}

static HRESULT dup_string(const WCHAR *s, WCHAR **out) {
    size_t n = (wcslen(s) + 1) * sizeof(WCHAR);
    *out = (WCHAR *)CoTaskMemAlloc(n);
    if (!*out) return E_OUTOFMEMORY;
    memcpy(*out, s, n);
    return S_OK;
}

/* ------------------------------------------------------------------ KERB_INTERACTIVE_UNLOCK_LOGON packing */

static HRESULT pack_unlock_logon(const WCHAR *domain, const WCHAR *user, const WCHAR *pass,
                                 KERB_LOGON_SUBMIT_TYPE type, BYTE **out, DWORD *outLen) {
    size_t ld = wcslen(domain) * sizeof(WCHAR), lu = wcslen(user) * sizeof(WCHAR), lp = wcslen(pass) * sizeof(WCHAR);
    DWORD cb = (DWORD)(sizeof(KERB_INTERACTIVE_UNLOCK_LOGON) + ld + lu + lp);
    KERB_INTERACTIVE_UNLOCK_LOGON *k = (KERB_INTERACTIVE_UNLOCK_LOGON *)CoTaskMemAlloc(cb);
    if (!k) return E_OUTOFMEMORY;
    ZeroMemory(k, cb);
    BYTE *buf = (BYTE *)k + sizeof(*k);
    KERB_INTERACTIVE_LOGON *l = &k->Logon;
    l->MessageType = type;

    memcpy(buf, domain, ld);
    l->LogonDomainName.Length = l->LogonDomainName.MaximumLength = (USHORT)ld;
    l->LogonDomainName.Buffer = (PWSTR)(buf - (BYTE *)k); /* offsets, as LSA expects */
    buf += ld;

    memcpy(buf, user, lu);
    l->UserName.Length = l->UserName.MaximumLength = (USHORT)lu;
    l->UserName.Buffer = (PWSTR)(buf - (BYTE *)k);
    buf += lu;

    memcpy(buf, pass, lp);
    l->Password.Length = l->Password.MaximumLength = (USHORT)lp;
    l->Password.Buffer = (PWSTR)(buf - (BYTE *)k);

    *out = (BYTE *)k;
    *outLen = cb;
    return S_OK;
}

static HRESULT negotiate_package(ULONG *pkg) {
    HANDLE lsa;
    NTSTATUS st = LsaConnectUntrusted(&lsa);
    if (st != STATUS_SUCCESS) return HRESULT_FROM_NT(st);
    LSA_STRING name;
    name.Buffer = (PCHAR)NEGOSSP_NAME_A;
    name.Length = (USHORT)strlen(name.Buffer);
    name.MaximumLength = name.Length + 1;
    st = LsaLookupAuthenticationPackage(lsa, &name, pkg);
    LsaDeregisterLogonProcess(lsa);
    return st == STATUS_SUCCESS ? S_OK : HRESULT_FROM_NT(st);
}

/* ------------------------------------------------------------------ pipe listener */

/* Message from PCLink.exe: UTF-16 "domain\0user\0password\0" */
static BOOL parse_message(Provider *p, WCHAR *msg, DWORD chars) {
    WCHAR *parts[3];
    DWORD start = 0, n = 0;
    for (DWORD i = 0; i < chars && n < 3; i++) {
        if (msg[i] == 0) {
            parts[n++] = msg + start;
            start = i + 1;
        }
    }
    if (n != 3) return FALSE;
    if (wcslen(parts[1]) == 0 || wcslen(parts[0]) >= MAX_FIELD || wcslen(parts[1]) >= MAX_FIELD ||
        wcslen(parts[2]) >= MAX_FIELD)
        return FALSE;
    EnterCriticalSection(&p->lock);
    wcscpy_s(p->domain, MAX_FIELD, parts[0]);
    wcscpy_s(p->user, MAX_FIELD, parts[1]);
    wcscpy_s(p->pass, MAX_FIELD, parts[2]);
    p->ready = TRUE;
    LeaveCriticalSection(&p->lock);
    return TRUE;
}

static DWORD WINAPI pipe_thread(LPVOID arg) {
    Provider *p = (Provider *)arg;
    SECURITY_ATTRIBUTES sa = {sizeof(sa), NULL, FALSE};
    /* SYSTEM: full; interactive users: read/write. */
    if (!ConvertStringSecurityDescriptorToSecurityDescriptorW(L"D:P(A;;GA;;;SY)(A;;GRGW;;;IU)", SDDL_REVISION_1,
                                                              &sa.lpSecurityDescriptor, NULL))
        return 1;
    OVERLAPPED ov;
    HANDLE connected = CreateEventW(NULL, TRUE, FALSE, NULL);
    WCHAR *buf = (WCHAR *)LocalAlloc(LPTR, 4096 * sizeof(WCHAR));

    while (WaitForSingleObject(p->stopEvent, 0) == WAIT_TIMEOUT) {
        HANDLE pipe = CreateNamedPipeW(PIPE_NAME, PIPE_ACCESS_INBOUND | FILE_FLAG_OVERLAPPED | FILE_FLAG_FIRST_PIPE_INSTANCE,
                                       PIPE_TYPE_MESSAGE | PIPE_READMODE_MESSAGE | PIPE_WAIT | PIPE_REJECT_REMOTE_CLIENTS,
                                       1, 0, 4096 * sizeof(WCHAR), 0, &sa);
        if (pipe == INVALID_HANDLE_VALUE) {
            if (WaitForSingleObject(p->stopEvent, 2000) != WAIT_TIMEOUT) break;
            continue;
        }
        ZeroMemory(&ov, sizeof(ov));
        ResetEvent(connected);
        ov.hEvent = connected;
        BOOL ok = ConnectNamedPipe(pipe, &ov);
        DWORD err = ok ? ERROR_PIPE_CONNECTED : GetLastError();
        if (err == ERROR_IO_PENDING) {
            HANDLE waits[2] = {connected, p->stopEvent};
            DWORD w = WaitForMultipleObjects(2, waits, FALSE, INFINITE);
            if (w != WAIT_OBJECT_0) {
                CancelIo(pipe);
                CloseHandle(pipe);
                break;
            }
            err = ERROR_PIPE_CONNECTED;
        }
        if (err == ERROR_PIPE_CONNECTED) {
            DWORD read = 0;
            ZeroMemory(&ov, sizeof(ov));
            ResetEvent(connected);
            ov.hEvent = connected;
            if (!ReadFile(pipe, buf, (4096 - 1) * sizeof(WCHAR), NULL, &ov) && GetLastError() == ERROR_IO_PENDING) {
                if (WaitForSingleObject(connected, 5000) != WAIT_OBJECT_0) CancelIo(pipe);
            }
            if (GetOverlappedResult(pipe, &ov, &read, FALSE) && read >= 3 * sizeof(WCHAR)) {
                buf[read / sizeof(WCHAR)] = 0;
                if (parse_message(p, buf, read / sizeof(WCHAR))) {
                    ICredentialProviderEvents *ev = NULL;
                    UINT_PTR ctx = 0;
                    EnterCriticalSection(&p->lock);
                    ev = p->events;
                    ctx = p->adviseContext;
                    if (ev) ICredentialProviderEvents_AddRef(ev);
                    LeaveCriticalSection(&p->lock);
                    if (ev) {
                        ICredentialProviderEvents_CredentialsChanged(ev, ctx);
                        ICredentialProviderEvents_Release(ev);
                    }
                }
            }
            SecureZeroMemory(buf, 4096 * sizeof(WCHAR));
            DisconnectNamedPipe(pipe);
        }
        CloseHandle(pipe);
    }
    SecureZeroMemory(buf, 4096 * sizeof(WCHAR));
    LocalFree(buf);
    CloseHandle(connected);
    LocalFree(sa.lpSecurityDescriptor);
    return 0;
}

/* ------------------------------------------------------------------ ICredentialProviderCredential */

#define CRED(This) ((Credential *)(This))

static HRESULT STDMETHODCALLTYPE cred_QueryInterface(ICredentialProviderCredential *This, REFIID riid, void **ppv) {
    if (IsEqualIID(riid, &IID_IUnknown) || IsEqualIID(riid, &IID_ICredentialProviderCredential)) {
        *ppv = This;
        ICredentialProviderCredential_AddRef(This);
        return S_OK;
    }
    *ppv = NULL;
    return E_NOINTERFACE;
}
static ULONG STDMETHODCALLTYPE cred_AddRef(ICredentialProviderCredential *This) {
    return InterlockedIncrement(&CRED(This)->refs);
}
static ULONG STDMETHODCALLTYPE cred_Release(ICredentialProviderCredential *This) {
    LONG r = InterlockedDecrement(&CRED(This)->refs);
    if (r == 0) {
        HeapFree(GetProcessHeap(), 0, This);
        InterlockedDecrement(&g_dllRefs);
    }
    return r;
}
static HRESULT STDMETHODCALLTYPE cred_Advise(ICredentialProviderCredential *This, ICredentialProviderCredentialEvents *e) {
    (void)This; (void)e;
    return S_OK;
}
static HRESULT STDMETHODCALLTYPE cred_UnAdvise(ICredentialProviderCredential *This) {
    (void)This;
    return S_OK;
}
static HRESULT STDMETHODCALLTYPE cred_SetSelected(ICredentialProviderCredential *This, BOOL *pbAutoLogon) {
    Provider *p = CRED(This)->provider;
    *pbAutoLogon = FALSE;
    if (!p) return S_OK;
    EnterCriticalSection(&p->lock);
    *pbAutoLogon = p->ready;
    LeaveCriticalSection(&p->lock);
    return S_OK;
}
static HRESULT STDMETHODCALLTYPE cred_SetDeselected(ICredentialProviderCredential *This) {
    (void)This;
    return S_OK;
}
static HRESULT STDMETHODCALLTYPE cred_GetFieldState(ICredentialProviderCredential *This, DWORD id,
                                                    CREDENTIAL_PROVIDER_FIELD_STATE *s,
                                                    CREDENTIAL_PROVIDER_FIELD_INTERACTIVE_STATE *is) {
    (void)This;
    if (id >= FI_COUNT || !s || !is) return E_INVALIDARG;
    *s = CPFS_DISPLAY_IN_BOTH;
    *is = CPFIS_NONE;
    return S_OK;
}
static HRESULT STDMETHODCALLTYPE cred_GetStringValue(ICredentialProviderCredential *This, DWORD id, LPWSTR *ppsz) {
    Provider *p = CRED(This)->provider;
    if (id == FI_TITLE) return dup_string(k_title, ppsz);
    if (id == FI_SUBTITLE) return dup_string(p && p->status[0] ? p->status : k_subtitle, ppsz);
    return E_INVALIDARG;
}
static HRESULT STDMETHODCALLTYPE cred_GetBitmapValue(ICredentialProviderCredential *This, DWORD id, HBITMAP *b) {
    (void)This; (void)id; (void)b;
    return E_NOTIMPL;
}
static HRESULT STDMETHODCALLTYPE cred_GetCheckboxValue(ICredentialProviderCredential *This, DWORD id, BOOL *c, LPWSTR *l) {
    (void)This; (void)id; (void)c; (void)l;
    return E_NOTIMPL;
}
static HRESULT STDMETHODCALLTYPE cred_GetSubmitButtonValue(ICredentialProviderCredential *This, DWORD id, DWORD *adj) {
    (void)This; (void)id; (void)adj;
    return E_NOTIMPL;
}
static HRESULT STDMETHODCALLTYPE cred_GetComboBoxValueCount(ICredentialProviderCredential *This, DWORD id, DWORD *n, DWORD *sel) {
    (void)This; (void)id; (void)n; (void)sel;
    return E_NOTIMPL;
}
static HRESULT STDMETHODCALLTYPE cred_GetComboBoxValueAt(ICredentialProviderCredential *This, DWORD id, DWORD i, LPWSTR *s) {
    (void)This; (void)id; (void)i; (void)s;
    return E_NOTIMPL;
}
static HRESULT STDMETHODCALLTYPE cred_SetStringValue(ICredentialProviderCredential *This, DWORD id, LPCWSTR s) {
    (void)This; (void)id; (void)s;
    return E_NOTIMPL;
}
static HRESULT STDMETHODCALLTYPE cred_SetCheckboxValue(ICredentialProviderCredential *This, DWORD id, BOOL c) {
    (void)This; (void)id; (void)c;
    return E_NOTIMPL;
}
static HRESULT STDMETHODCALLTYPE cred_SetComboBoxSelectedValue(ICredentialProviderCredential *This, DWORD id, DWORD sel) {
    (void)This; (void)id; (void)sel;
    return E_NOTIMPL;
}
static HRESULT STDMETHODCALLTYPE cred_CommandLinkClicked(ICredentialProviderCredential *This, DWORD id) {
    (void)This; (void)id;
    return E_NOTIMPL;
}

static HRESULT STDMETHODCALLTYPE cred_GetSerialization(ICredentialProviderCredential *This,
                                                       CREDENTIAL_PROVIDER_GET_SERIALIZATION_RESPONSE *pcpgsr,
                                                       CREDENTIAL_PROVIDER_CREDENTIAL_SERIALIZATION *pcpcs,
                                                       LPWSTR *ppszOptionalStatusText,
                                                       CREDENTIAL_PROVIDER_STATUS_ICON *pcpsiOptionalStatusIcon) {
    Provider *p = CRED(This)->provider;
    *ppszOptionalStatusText = NULL;
    *pcpsiOptionalStatusIcon = CPSI_NONE;
    ZeroMemory(pcpcs, sizeof(*pcpcs));
    *pcpgsr = CPGSR_NO_CREDENTIAL_NOT_FINISHED;
    if (!p) return S_OK;

    EnterCriticalSection(&p->lock);
    BOOL ready = p->ready;
    HRESULT hr = S_OK;
    if (ready) {
        BYTE *blob = NULL;
        DWORD cb = 0;
        hr = pack_unlock_logon(p->domain, p->user, p->pass, KerbWorkstationUnlockLogon, &blob, &cb);
        if (SUCCEEDED(hr)) {
            ULONG pkg = 0;
            hr = negotiate_package(&pkg);
            if (SUCCEEDED(hr)) {
                pcpcs->ulAuthenticationPackage = pkg;
                pcpcs->clsidCredentialProvider = CLSID_PCLinkCP;
                pcpcs->rgbSerialization = blob;
                pcpcs->cbSerialization = cb;
                *pcpgsr = CPGSR_RETURN_CREDENTIAL_FINISHED;
            } else {
                SecureZeroMemory(blob, cb);
                CoTaskMemFree(blob);
            }
        }
    }
    LeaveCriticalSection(&p->lock);
    provider_clear_creds(p); /* one use only */

    if (!ready || FAILED(hr)) {
        *pcpgsr = CPGSR_NO_CREDENTIAL_NOT_FINISHED;
        dup_string(L"Use the PC Link app on your phone to unlock this PC.", ppszOptionalStatusText);
        *pcpsiOptionalStatusIcon = CPSI_WARNING;
        return S_OK;
    }
    return S_OK;
}

static HRESULT STDMETHODCALLTYPE cred_ReportResult(ICredentialProviderCredential *This, NTSTATUS ntsStatus,
                                                   NTSTATUS ntsSubstatus, LPWSTR *ppszOptionalStatusText,
                                                   CREDENTIAL_PROVIDER_STATUS_ICON *pcpsiOptionalStatusIcon) {
    Provider *p = CRED(This)->provider;
    (void)ntsSubstatus;
    *ppszOptionalStatusText = NULL;
    *pcpsiOptionalStatusIcon = CPSI_NONE;
    if (!p) return S_OK;
    provider_clear_creds(p);
    if (ntsStatus != STATUS_SUCCESS) {
        wcscpy_s(p->status, 256, L"Windows didn't accept the saved password. Set up phone unlock again.");
        dup_string(p->status, ppszOptionalStatusText);
        *pcpsiOptionalStatusIcon = CPSI_ERROR;
    }
    return S_OK;
}

static ICredentialProviderCredentialVtbl g_credVtbl = {
    cred_QueryInterface, cred_AddRef, cred_Release, cred_Advise, cred_UnAdvise, cred_SetSelected,
    cred_SetDeselected, cred_GetFieldState, cred_GetStringValue, cred_GetBitmapValue, cred_GetCheckboxValue,
    cred_GetSubmitButtonValue, cred_GetComboBoxValueCount, cred_GetComboBoxValueAt, cred_SetStringValue,
    cred_SetCheckboxValue, cred_SetComboBoxSelectedValue, cred_CommandLinkClicked, cred_GetSerialization,
    cred_ReportResult,
};

/* ------------------------------------------------------------------ ICredentialProvider */

#define PROV(This) ((Provider *)(This))

static void provider_stop_thread(Provider *p) {
    if (p->thread) {
        SetEvent(p->stopEvent);
        WaitForSingleObject(p->thread, 5000);
        CloseHandle(p->thread);
        p->thread = NULL;
    }
}

static HRESULT STDMETHODCALLTYPE prov_QueryInterface(ICredentialProvider *This, REFIID riid, void **ppv) {
    if (IsEqualIID(riid, &IID_IUnknown) || IsEqualIID(riid, &IID_ICredentialProvider)) {
        *ppv = This;
        ICredentialProvider_AddRef(This);
        return S_OK;
    }
    *ppv = NULL;
    return E_NOINTERFACE;
}
static ULONG STDMETHODCALLTYPE prov_AddRef(ICredentialProvider *This) {
    return InterlockedIncrement(&PROV(This)->refs);
}
static ULONG STDMETHODCALLTYPE prov_Release(ICredentialProvider *This) {
    Provider *p = PROV(This);
    LONG r = InterlockedDecrement(&p->refs);
    if (r == 0) {
        provider_stop_thread(p);
        provider_clear_creds(p);
        if (p->events) ICredentialProviderEvents_Release(p->events);
        if (p->cred) {
            p->cred->provider = NULL; /* LogonUI may still hold the credential */
            ICredentialProviderCredential_Release(&p->cred->iface);
        }
        CloseHandle(p->stopEvent);
        DeleteCriticalSection(&p->lock);
        HeapFree(GetProcessHeap(), 0, p);
        InterlockedDecrement(&g_dllRefs);
    }
    return r;
}

static HRESULT STDMETHODCALLTYPE prov_SetUsageScenario(ICredentialProvider *This, CREDENTIAL_PROVIDER_USAGE_SCENARIO cpus,
                                                       DWORD dwFlags) {
    Provider *p = PROV(This);
    (void)dwFlags;
    if (cpus != CPUS_UNLOCK_WORKSTATION) return E_NOTIMPL;
    p->cpus = cpus;
    if (!p->cred) {
        Credential *c = (Credential *)HeapAlloc(GetProcessHeap(), HEAP_ZERO_MEMORY, sizeof(Credential));
        if (!c) return E_OUTOFMEMORY;
        c->iface.lpVtbl = &g_credVtbl;
        c->refs = 1;
        c->provider = p;
        InterlockedIncrement(&g_dllRefs);
        p->cred = c;
    }
    if (!p->thread) {
        ResetEvent(p->stopEvent);
        p->thread = CreateThread(NULL, 0, pipe_thread, p, 0, NULL);
    }
    return S_OK;
}
static HRESULT STDMETHODCALLTYPE prov_SetSerialization(ICredentialProvider *This,
                                                       const CREDENTIAL_PROVIDER_CREDENTIAL_SERIALIZATION *s) {
    (void)This; (void)s;
    return E_NOTIMPL;
}
static HRESULT STDMETHODCALLTYPE prov_Advise(ICredentialProvider *This, ICredentialProviderEvents *e, UINT_PTR ctx) {
    Provider *p = PROV(This);
    EnterCriticalSection(&p->lock);
    if (p->events) ICredentialProviderEvents_Release(p->events);
    p->events = e;
    if (e) ICredentialProviderEvents_AddRef(e);
    p->adviseContext = ctx;
    LeaveCriticalSection(&p->lock);
    return S_OK;
}
static HRESULT STDMETHODCALLTYPE prov_UnAdvise(ICredentialProvider *This) {
    Provider *p = PROV(This);
    EnterCriticalSection(&p->lock);
    if (p->events) ICredentialProviderEvents_Release(p->events);
    p->events = NULL;
    p->adviseContext = 0;
    LeaveCriticalSection(&p->lock);
    return S_OK;
}
static HRESULT STDMETHODCALLTYPE prov_GetFieldDescriptorCount(ICredentialProvider *This, DWORD *n) {
    (void)This;
    *n = FI_COUNT;
    return S_OK;
}
static HRESULT STDMETHODCALLTYPE prov_GetFieldDescriptorAt(ICredentialProvider *This, DWORD i,
                                                           CREDENTIAL_PROVIDER_FIELD_DESCRIPTOR **pp) {
    (void)This;
    if (i >= FI_COUNT || !pp) return E_INVALIDARG;
    CREDENTIAL_PROVIDER_FIELD_DESCRIPTOR *d =
        (CREDENTIAL_PROVIDER_FIELD_DESCRIPTOR *)CoTaskMemAlloc(sizeof(CREDENTIAL_PROVIDER_FIELD_DESCRIPTOR));
    if (!d) return E_OUTOFMEMORY;
    ZeroMemory(d, sizeof(*d));
    d->dwFieldID = i;
    d->cpft = (i == FI_TITLE) ? CPFT_LARGE_TEXT : CPFT_SMALL_TEXT;
    HRESULT hr = dup_string(i == FI_TITLE ? k_title : k_subtitle, &d->pszLabel);
    if (FAILED(hr)) {
        CoTaskMemFree(d);
        return hr;
    }
    *pp = d;
    return S_OK;
}
static HRESULT STDMETHODCALLTYPE prov_GetCredentialCount(ICredentialProvider *This, DWORD *pdwCount, DWORD *pdwDefault,
                                                         BOOL *pbAutoLogonWithDefault) {
    Provider *p = PROV(This);
    *pdwCount = p->cred ? 1 : 0;
    EnterCriticalSection(&p->lock);
    BOOL ready = p->ready;
    LeaveCriticalSection(&p->lock);
    if (ready && p->cred) {
        *pdwDefault = 0;
        *pbAutoLogonWithDefault = TRUE;
    } else {
        *pdwDefault = CREDENTIAL_PROVIDER_NO_DEFAULT;
        *pbAutoLogonWithDefault = FALSE;
    }
    return S_OK;
}
static HRESULT STDMETHODCALLTYPE prov_GetCredentialAt(ICredentialProvider *This, DWORD i,
                                                      ICredentialProviderCredential **pp) {
    Provider *p = PROV(This);
    if (i != 0 || !p->cred || !pp) return E_INVALIDARG;
    *pp = &p->cred->iface;
    ICredentialProviderCredential_AddRef(*pp);
    return S_OK;
}

static ICredentialProviderVtbl g_provVtbl = {
    prov_QueryInterface, prov_AddRef, prov_Release, prov_SetUsageScenario, prov_SetSerialization, prov_Advise,
    prov_UnAdvise, prov_GetFieldDescriptorCount, prov_GetFieldDescriptorAt, prov_GetCredentialCount,
    prov_GetCredentialAt,
};

static HRESULT provider_create(REFIID riid, void **ppv) {
    Provider *p = (Provider *)HeapAlloc(GetProcessHeap(), HEAP_ZERO_MEMORY, sizeof(Provider));
    if (!p) return E_OUTOFMEMORY;
    p->iface.lpVtbl = &g_provVtbl;
    p->refs = 1;
    InitializeCriticalSection(&p->lock);
    p->stopEvent = CreateEventW(NULL, TRUE, FALSE, NULL);
    InterlockedIncrement(&g_dllRefs);
    HRESULT hr = ICredentialProvider_QueryInterface(&p->iface, riid, ppv);
    ICredentialProvider_Release(&p->iface);
    return hr;
}

/* ------------------------------------------------------------------ class factory & exports */

static HRESULT STDMETHODCALLTYPE cf_QueryInterface(IClassFactory *This, REFIID riid, void **ppv) {
    if (IsEqualIID(riid, &IID_IUnknown) || IsEqualIID(riid, &IID_IClassFactory)) {
        *ppv = This;
        return S_OK;
    }
    *ppv = NULL;
    return E_NOINTERFACE;
}
static ULONG STDMETHODCALLTYPE cf_AddRef(IClassFactory *This) {
    (void)This;
    InterlockedIncrement(&g_dllRefs);
    return 2;
}
static ULONG STDMETHODCALLTYPE cf_Release(IClassFactory *This) {
    (void)This;
    InterlockedDecrement(&g_dllRefs);
    return 1;
}
static HRESULT STDMETHODCALLTYPE cf_CreateInstance(IClassFactory *This, IUnknown *outer, REFIID riid, void **ppv) {
    (void)This;
    if (outer) return CLASS_E_NOAGGREGATION;
    return provider_create(riid, ppv);
}
static HRESULT STDMETHODCALLTYPE cf_LockServer(IClassFactory *This, BOOL lock) {
    (void)This;
    if (lock) InterlockedIncrement(&g_dllRefs);
    else InterlockedDecrement(&g_dllRefs);
    return S_OK;
}
static IClassFactoryVtbl g_cfVtbl = {cf_QueryInterface, cf_AddRef, cf_Release, cf_CreateInstance, cf_LockServer};
static IClassFactory g_cf = {&g_cfVtbl};

HRESULT WINAPI DllGetClassObject(REFCLSID rclsid, REFIID riid, void **ppv) {
    if (!IsEqualCLSID(rclsid, &CLSID_PCLinkCP)) return CLASS_E_CLASSNOTAVAILABLE;
    if (!IsEqualIID(riid, &IID_IClassFactory) && !IsEqualIID(riid, &IID_IUnknown)) return E_NOINTERFACE;
    *ppv = &g_cf;
    InterlockedIncrement(&g_dllRefs);
    return S_OK;
}

HRESULT WINAPI DllCanUnloadNow(void) {
    return g_dllRefs > 0 ? S_FALSE : S_OK;
}

BOOL WINAPI DllMain(HINSTANCE hinst, DWORD reason, LPVOID reserved) {
    (void)reserved;
    if (reason == DLL_PROCESS_ATTACH) {
        g_hinst = hinst;
        DisableThreadLibraryCalls(hinst);
    }
    return TRUE;
}
