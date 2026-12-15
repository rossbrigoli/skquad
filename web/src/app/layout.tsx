import type { Metadata } from "next";
import localFont from "next/font/local";
import "./globals.css";
import { TokenProvider } from "../lib/auth";
import { AttentionProvider } from "../lib/useAttention";
import { ThemeProvider } from "../lib/ThemeProvider";
import { THEME_INIT_SCRIPT } from "../lib/theme";
import { AppShell } from "../components/AppShell";
import { AuthGate } from "../components/AuthGate";

// UI v3 (S-396): Geist and Geist Mono, the skquad.ai typefaces. The variable
// woff2 files are vendored under ./fonts (SIL OFL 1.1, see Geist-OFL.txt) so
// the image build never needs to reach a font CDN.
const geistSans = localFont({
  src: "./fonts/Geist-Variable.woff2",
  variable: "--font-geist",
  weight: "100 900",
  display: "swap",
});

const geistMono = localFont({
  src: "./fonts/GeistMono-Variable.woff2",
  variable: "--font-geist-mono",
  weight: "100 900",
  display: "swap",
});

export const metadata: Metadata = {
  title: "Skquad",
  description: "Skquad control plane — redesigned UI (A/B testing)",
};

export default function RootLayout({ children }: { readonly children: React.ReactNode }) {
  return (
    <html lang="en" className={`${geistSans.variable} ${geistMono.variable}`} suppressHydrationWarning>
      <head>
        {/* Pre-paint theme application (S-101): prevents a flash of the
            wrong theme before React hydrates. Keep in sync with lib/theme.ts. */}
        <script dangerouslySetInnerHTML={{ __html: THEME_INIT_SCRIPT }} />
      </head>
      <body>
        <ThemeProvider>
          <TokenProvider>
            <AttentionProvider>
              <AuthGate>
                <AppShell>{children}</AppShell>
              </AuthGate>
            </AttentionProvider>
          </TokenProvider>
        </ThemeProvider>
      </body>
    </html>
  );
}
