"""用固定示例数据生成 README 中的 Oh My CPA 凭证预览。"""

from base64 import b64encode
from pathlib import Path
from subprocess import run
from tempfile import TemporaryDirectory

ROOT = Path(__file__).resolve().parents[1]
OUTPUT = ROOT / "docs/oauth-card.webp"
PLAN = "M Plan Build"


def gauge(
    x: int, name: str, percent: int, color: str, reset: str, extra: str = ""
) -> str:
    return f"""
    <g transform="translate({x} 0)">
      <text y="134">{name} {PLAN}</text>
      <text x="216" y="134" text-anchor="end" fill="#78787c">剩余</text>
      <text x="248" y="134" text-anchor="end" fill="#1e1e20" font-weight="600">{percent}%</text>
      <rect y="144" width="248" height="6" rx="2" fill="#e3e3e5"/>
      <rect y="144" width="{248 * percent / 100}" height="6" rx="2" fill="{color}"/>
      <g fill="#78787c">
        <text y="168">剩余 {percent}%{extra}</text>
        <text x="248" y="168" text-anchor="end">{reset}</text>
      </g>
    </g>"""


def card_svg() -> str:
    logo = b64encode((ROOT / "assets/minimax.png").read_bytes()).decode("ascii")
    return f"""<svg xmlns="http://www.w3.org/2000/svg" xmlns:xlink="http://www.w3.org/1999/xlink"
 width="1152" height="464" viewBox="0 0 576 232"
 font-family="system-ui, PingFang SC, Microsoft YaHei, Noto Sans CJK SC, sans-serif" font-size="12" fill="#525255">
 <rect width="576" height="232" fill="#ededee"/>
 <rect x="12" y="12" width="552" height="208" rx="12" fill="#f7f7f8" stroke="#d9d9db"/>
 <path d="M12 56V24Q12 12 24 12H552Q564 12 564 24V56Z" fill="#f2f2f3"/>
 <path d="M12 56H564" stroke="#e6e6e7"/>
 <image x="28" y="25" width="18" height="18" xlink:href="data:image/png;base64,{logo}"/>
 <g fill="#1e1e20" font-size="13" font-weight="600">
   <text x="54" y="39">MiniMax Code OAuth</text>
   <text x="196" y="39" font-size="12" font-weight="400" fill="#78787c">1</text>
   <text x="28" y="83">小大老师</text>
 </g>
 <text x="28" y="104">{PLAN}</text>
 <g fill="#059669">
   <circle cx="157" cy="89" r="3"/>
   <text x="166" y="93">正常</text>
   <rect x="422" y="81" width="28" height="16" rx="8"/>
   <circle cx="442" cy="89" r="6" fill="white"/>
 </g>
 <g fill="none" stroke="#525255" stroke-width="1.3" stroke-linejoin="round" stroke-linecap="round">
   <path d="M469 95l1-4 9-9 3 3-9 9z M477 84l3 3"/>
   <path d="M515 89a7 7 0 1 1-2-5l1 1m0-4v4h-4"/>
 </g>
 <circle cx="533" cy="89" r="1.3"/><circle cx="538" cy="89" r="1.3"/><circle cx="543" cy="89" r="1.3"/>
 {gauge(28, "5 小时", 82, "#059669", "2小时15分后")}
 {gauge(300, "每周", 56, "#b45309", "3天后", "，套餐到期 2027-02-10")}
 <text x="28" y="199" fill="#78787c">可用重置卡（最早到期 2027-01-31 23:59）</text>
 <text x="270" y="199">2 张</text>
 <text x="312" y="199" fill="#78787c">今日已签到</text>
 <text x="378" y="199">1 次</text>
</svg>"""


def main() -> None:
    with TemporaryDirectory(dir=OUTPUT.parent) as work:
        source = Path(work) / "card.svg"
        png = source.with_suffix(".png")
        webp = source.with_suffix(".webp")
        source.write_text(card_svg(), encoding="utf-8")
        run(["sips", "-s", "format", "png", source, "--out", png], check=True)
        run(["cwebp", "-quiet", "-lossless", png, "-o", webp], check=True)
        webp.replace(OUTPUT)


if __name__ == "__main__":
    main()
