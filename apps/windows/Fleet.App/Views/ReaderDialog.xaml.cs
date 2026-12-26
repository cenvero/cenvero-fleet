// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

namespace Fleet.App.Views;

/// <summary>The beginning of a text file on a server.</summary>
public sealed partial class ReaderDialog : ContentDialog
{
    public ReaderDialog(FleetClient client, string server, FileEntry entry)
    {
        InitializeComponent();
        Title = entry.Name;
        Facts.Text = $"{server}, {Numbers.Bytes(entry.Size)}";
        Read(client, server, entry);
    }

    /// <summary>A file of the app itself.</summary>
    public ReaderDialog(string title, string file)
    {
        InitializeComponent();
        (Title, Facts.Visibility) = (title, Visibility.Collapsed);
        try { (Words.Text, Words.Visibility, Busy.IsActive) = (File.ReadAllText(file), Visibility.Visible, false); }
        catch (Exception problem) when (problem is IOException or UnauthorizedAccessException) { Say("This file is missing", "Download the app again."); }
    }

    /// <summary>A text that is here already.</summary>
    public static ReaderDialog Of(string title, string text, string wrong, Func<string, Task<string?>> save)
    {
        var dialog = new ReaderDialog(title, "", isText: true);
        dialog.Words.Text = text.ReplaceLineEndings("\r");
        dialog.Words.IsReadOnly = false;
        void Say(string? words) => (dialog.Facts.Text, dialog.Facts.Style, dialog.Facts.Visibility) = (words ?? "", Controls.Paint.Style("FieldError"), string.IsNullOrEmpty(words) ? Visibility.Collapsed : Visibility.Visible);
        Say(wrong);
        (dialog.PrimaryButtonText, dialog.CloseButtonText, dialog.IsPrimaryButtonEnabled) = ("Save", "Close", false);
        dialog.Words.TextChanged += (_, _) => dialog.IsPrimaryButtonEnabled = true;
        dialog.PrimaryButtonClick += async (_, args) =>
        {
            var wait = args.GetDeferral();
            if (await save(dialog.Words.Text.ReplaceLineEndings("\n")) is { } problem) { args.Cancel = true; Say(problem); }
            wait.Complete();
        };
        return dialog;
    }

    private ReaderDialog(string title, string _, bool isText)
    {
        InitializeComponent();
        (Title, Facts.Visibility, Words.Visibility, Busy.IsActive) = (title, Visibility.Collapsed, isText ? Visibility.Visible : Visibility.Collapsed, false);
    }

    private async void Read(FleetClient client, string server, FileEntry entry)
    {
        try
        {
            var file = await client.Preview(server, entry.Path);
            if (file.Binary) { Say("Not a text file", "Download it to open it on this PC."); return; }
            if (file.Truncated) Facts.Text += ", the first 256 KB";
            (Words.Text, Words.Visibility, Busy.IsActive) = (file.Content, Visibility.Visible, false);
        }
        catch (FleetError problem) { Say("This file can’t be shown", problem.Message); }
    }

    private void Say(string title, string text) => (NothingTitle.Text, NothingText.Text, Nothing.Visibility, Busy.IsActive) = (title, text, Visibility.Visible, false);
}
