"""Run with Playwright and a built TailShare executable. No network peers required."""
import os
import subprocess
import sys
from playwright.sync_api import sync_playwright


def verify(browser, url, locale, expected):
    page = browser.new_page(locale=locale, viewport={"width": 360, "height": 780})
    errors = []
    page.on("pageerror", lambda exc: errors.append(str(exc)))
    page.set_default_timeout(4000)
    page.goto(url)
    page.wait_for_function("!document.getElementById('connect').disabled")
    assert page.locator("html").get_attribute("lang") == expected
    assert "#" not in page.url
    state = dict(Self="Self", Status="connected",
                 Peers=[dict(ID="target", Name="Друг", Online=True, FP="a" * 64)],
                 Offers=[dict(ID="offer", Kind="link", Total=12, Peer="Sender")],
                 Received=[dict(Peer="Sender", Value="Доставлено")])
    page.route("**/api", lambda route: route.fulfill(json=state))
    page.evaluate("window.dispatchEvent(new Event('online'))")
    page.locator("#peer").select_option("target")
    page.locator("#value").fill("Test черновик")
    for lang, status, accept in [("ru", "Подключено", "Принять"), ("en", "Connected", "Accept")]:
        page.locator("#language").select_option(lang)
        assert page.locator("#status").inner_text() == status
        assert page.locator("#offers button").first.inner_text() == accept
        assert page.locator("#received pre").inner_text() == "Доставлено"
        assert page.locator("#peer").input_value() == "target"
        assert page.locator("#value").input_value() == "Test черновик"
        assert page.evaluate("document.documentElement.scrollWidth <= innerWidth")
    page.evaluate("window.dispatchEvent(new Event('offline'))")
    page.locator("#language").select_option("ru")
    assert page.locator("#received").inner_text() == ""
    assert page.locator("#status").inner_text() == "Связь прервана"
    assert page.locator("#send").is_disabled()
    assert page.evaluate("Object.keys(localStorage)") == ["tailshare.language"]
    page.reload()
    page.wait_for_function("document.documentElement.lang === 'ru'")
    assert "полный адрес" in page.locator("#status").inner_text()
    assert not errors, errors
    page.close()


with subprocess.Popen([sys.argv[1], "web"], stdout=subprocess.PIPE, text=True) as server:
    try:
        address = server.stdout.readline().strip()
        with sync_playwright() as pw:
            chromium = pw.chromium.launch(executable_path=os.getenv("CHROMIUM"))
            for language, default in [("ru-RU", "ru"), ("en-US", "en"), ("de-DE", "en")]:
                verify(chromium, address, language, default)
            chromium.close()
    finally:
        server.terminate()
print("PASS: browser language, fallback, live switching, draft, recipient, privacy")
