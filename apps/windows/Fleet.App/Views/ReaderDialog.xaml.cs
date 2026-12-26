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
