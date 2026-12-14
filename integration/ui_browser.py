"""Run by hack/ui.sh against a disposable Broker image, Dex and Chrome profile."""
import json
import os
import shutil
import subprocess
import sys
from pathlib import Path

from playwright.sync_api import expect, sync_playwright

BASE = "https://127.0.0.1:8443"
SECRET = "fixture-ui-personal"


def provision(user_id):
    mode, container = sys.argv[1:]
    execute = ["docker", "exec", "-i", container]
    if mode == "external":
        # The database owner already created the gateways and targets in ui.sh.
        subprocess.run([*execute, "psql", "-q", "-v", "ON_ERROR_STOP=1", "-U", "postgres",
                        "-v", "registrar=" + user_id], text=True, check=True, input="""
            INSERT INTO registrars(gateway_id,issuer,subject)
            SELECT 'okd-main',issuer,subject FROM users WHERE id=:'registrar';
        """)
        return
    for gateway, uri, target, backend, service, discovery in [
        ("okd-main", "spiffe://lab/gateway", "fc", "dedicated", "Firecrawl", True),
        ("other", "spiffe://lab/other", "hidden", "private", "Other", False),
    ]:
        spec = {"gatewayId": gateway, "clientURI": uri, "registrarUserId": user_id,
                "targetId": target, "backend": backend, "service": service,
                "mode": "Personal", "discoveryEnabled": discovery}
        subprocess.run([*execute, "/cred-broker", "provision"], input=json.dumps(spec),
                       text=True, check=True)


def check(page):
    errors = []
    page.on("pageerror", lambda error: errors.append(error.name))
    page.set_default_timeout(7500)

    def button(name):
        return page.get_by_role("button", name=name, exact=True)

    def capture(name):
        assert page.evaluate("document.documentElement.scrollWidth <= innerWidth")
        if os.environ.get("UI_SCREENSHOTS"):
            page.screenshot(path=str(Path(os.environ["UI_SCREENSHOTS"]) / (name + ".png")), full_page=True)

    def profile():
        response = page.request.get(BASE + "/v1/me")
        assert response.ok and SECRET not in response.text()
        return response.json()

    def confirm():
        page.locator("#submit").click()
        expect(page.locator("dialog")).not_to_be_visible()
        expect(page.locator("body")).to_have_js_property("inert", False)

    page.goto(BASE)
    expect(page.locator(".login")).to_be_visible()
    capture("login")
    def login(tab, name):
        tab.locator(".login").click()
        tab.locator('input[name="login"]').fill(name + "@example.invalid")
        tab.locator('input[name="password"]').fill("oidc-test-password")
        tab.locator('button[type="submit"]').first.click()
        expect(tab.locator("#nav-credentials")).to_be_visible()

    login(page, "alice")
    expect(page.get_by_text("等待网关 Key 登记")).to_be_visible()
    me = profile()
    assert me["targets"] == []
    alice = me["userId"]
    # Provision the verified user, then register one key through the management API.
    registration = BASE + "/v1/gateways/okd-main/keys/alice-work"
    headers = {"X-Cred-Broker": "1", "X-Cred-Broker-User": alice}
    owner = {"ownerId": alice}
    assert page.request.put(registration, headers=headers, data=owner).status == 403
    provision(alice)
    assert page.request.put(registration, headers=headers, data=owner).status == 204
    button("刷新").click()
    expect(button("＋ 添加凭据")).to_be_enabled()
    assert [t["targetId"] for t in profile()["targets"]] == ["fc"]
    assert "hidden-operation" not in str(profile())
    # The two tabs share the session cookie. Keep Alice's form open until
    # Bob is signed in. Bob must never receive the key from that form.
    button("＋ 添加凭据").click()
    page.get_by_label("凭据名称", exact=True).fill("stale-tab")
    page.locator('input[type="password"]').fill(SECRET)
    other = page.context.new_page()
    other.set_default_timeout(7500)
    other.goto(BASE)
    other.locator("#logout").click()
    login(other, "bob")
    assert profile()["userId"] != alice
    with page.expect_response(BASE + "/v1/credentials") as result:
        page.locator("#submit").click()
    assert result.value.status == 409 and profile()["credentials"] == []
    expect(page.locator("#dialog-error")).to_contain_text("归属")
    expect(page.locator('input[type="password"]')).to_have_value("")
    page.locator("#cancel").click()
    button("刷新").click()
    expect(page.get_by_text("等待网关 Key 登记")).to_be_visible()
    assert "alice-work" not in page.content()
    other.locator("#logout").click()
    expect(other.locator(".login")).to_be_visible()
    other.close()
    page.goto(BASE)
    login(page, "alice")
    assert profile()["userId"] == alice
    print("Cross-tab Alice to Bob: stale form rejected and credential list empty")
    button("＋ 添加凭据").click()
    page.get_by_label("凭据名称", exact=True).fill("工作账号")
    page.locator('input[type="password"]').fill(SECRET)
    confirm()
    expect(page.get_by_text("工作账号", exact=True)).to_be_visible()
    assert SECRET not in page.content()
    assert page.evaluate("localStorage.length + sessionStorage.length") == 0
    capture("credentials")
    button("绑定").click()
    page.get_by_label("发现凭据", exact=True).select_option(index=1)
    button("设置发现凭据").click()
    confirm()
    assert len(profile()["discoveryBindings"]) == 1 and not profile()["bindings"]
    page.get_by_role("checkbox", name="firecrawl_search").check()
    page.get_by_role("checkbox", name="firecrawl_credit_usage").check()
    button("手动添加").click()
    page.locator("textarea").fill("other_operation")
    confirm()
    expect(page.get_by_text("已选 3 / 100")).to_be_visible()
    page.get_by_label("调用凭据", exact=True).select_option(index=1)
    capture("tools")
    button("绑定所选").click()
    confirm()
    assert {b["operation"] for b in profile()["bindings"]} == {
        "firecrawl_search", "firecrawl_credit_usage", "other_operation"}
    page.set_viewport_size({"width": 375, "height": 810})
    capture("mobile")
    page.get_by_label("搜索工具").fill("credit")
    page.get_by_role("checkbox", name="全选当前结果").check()
    button("解除绑定").click()
    confirm()
    assert len(profile()["bindings"]) == 2 and len(profile()["discoveryBindings"]) == 1
    page.locator("#nav-credentials").click()
    capture("credentials-mobile")
    button("轮换").click()
    secret = page.locator('input[type="password"]')
    secret.fill("x" * 4097)
    page.locator("#submit").click()
    expect(page.locator("#dialog-error")).to_contain_text("4096")
    assert profile()["credentials"][0]["version"] == 1
    secret.fill(SECRET + "-new")
    confirm()
    assert profile()["credentials"][0]["version"] == 2
    button("停用").click()
    confirm()
    assert profile()["credentials"][0]["status"] == "disabled"
    page.locator("#nav-bindings").click()
    expect(page.locator(".discovery small")).to_contain_text("已停用")
    assert page.request.delete(registration, headers=headers).status == 204
    button("刷新").click()
    stale = button("解除失效绑定")
    expect(stale).to_have_count(3)
    for _ in range(3):
        stale.first.click()
        confirm()
    assert not profile()["bindings"] and not profile()["discoveryBindings"]
    page.locator("#nav-credentials").click()
    button("删除").click()
    confirm()
    data = profile()
    assert data["credentials"][0]["status"] in ("deleting", "destroyed")
    assert not data["bindings"] and not data["discoveryBindings"]
    # While an account refresh is in flight neither logout nor a new form
    # may race the response. Test with a real request and a delayed reply.
    def hold_profile(route):
        assert page.evaluate("document.body.inert")
        route.continue_()

    page.route(BASE + "/v1/me", hold_profile, times=1)
    button("刷新").click()
    expect(page.locator("body")).to_have_js_property("inert", False)
    button("退出登录").click()
    expect(page.locator(".login")).to_be_visible()
    assert page.request.get(BASE + "/v1/me").status == 401
    assert "工作账号" not in page.content() and not errors, errors
    print("Chrome: login, enrollment, credentials, tool batches, independent discovery, mobile and logout passed")


with sync_playwright() as pw:
    browser = pw.chromium.launch(executable_path=shutil.which("google-chrome") or shutil.which("chromium"), headless=True, args=["--no-proxy-server"])
    try:
        context = browser.new_context(ignore_https_errors=True, viewport={"width": 1280, "height": 850})
        check(context.new_page())
    finally:
        browser.close()
